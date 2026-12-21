import { describe, expect, it } from "vitest";
import {
  chooseSlices,
  fittingPrefix,
  MIN_SLICE_SHORT,
  planSlices,
  shortSides,
  shouldSlice,
  SLICE_OVERLAP,
  sliceRanges,
  sliceSteps,
  type SliceEncoder,
  type SliceRect,
} from "./image-slices";

const MAX = 1600;
const LIMITS = { max_side: MAX, image_bytes: 3_750_000 };
const ROOM = { count: 20, bytes: 31 * 1024 * 1024 };

describe("slice constants", () => {
  it("keeps the overlap and budget floor", () => {
    expect([SLICE_OVERLAP, MIN_SLICE_SHORT]).toEqual([48, 720]);
  });
});

describe("shouldSlice", () => {
  // The exact cross-client parity table (#36170), checked with max_side = 1600 on web and Android.
  const notSliced: [number, number][] = [
    [1800, 850], // moderate landscape diagram, 2.12:1
    [2000, 900], // landscape diagram, 2.22:1
    [2560, 1080], // ultrawide screenshot, 2.37:1
    [3200, 1200], // wide diagram, 2.67:1 but only 3:1-wide gate and 600 px floor
    [1080, 2400], // moderate tall capture, 2.22:1
    [1080, 2600], // tall capture, 2.41:1, still under 2.5
    [400, 2000], // narrow strip, but scaled long side 2000 < 2400 gain floor
  ];
  const sliced: [number, number, number][] = [
    [1080, 3000, 2], // true scrolling capture, 2.78:1
    [1080, 8400, 6], // long scrolling capture
    [2160, 6000, 3], // high-resolution tall capture, s0 = 1600
    [4000, 1000, 3], // extreme wide panorama, 4:1
    [400, 3200, 3], // narrow strip; overlap-aware geometry needs three (two cover only 3152 px)
  ];

  it.each(notSliced)("does not slice %s × %s", (width, height) => {
    expect(shouldSlice(width, height, MAX)).toBe(false);
  });

  it.each(sliced)("slices %s × %s into %s ranges at s0", (width, height, expectedSlices) => {
    expect(shouldSlice(width, height, MAX)).toBe(true);
    const short = Math.min(width, height);
    const long = Math.max(width, height);
    const s0 = Math.min(short, MAX);
    expect(sliceRanges(long, short, s0, MAX)).toHaveLength(expectedSlices);
  });

  it("draws the orientation-aware aspect line exactly (2.5:1 tall, 3:1 wide)", () => {
    // Tall: use a smaller max_side so the 600 px gate (a 2.0:1 floor there) does not bind first. Exactly 2.5:1 is
    // not past the gate; one more pixel is.
    expect(shouldSlice(1000, 2500, 1200)).toBe(false); // 2*2500 == 5*1000
    expect(shouldSlice(1000, 2501, 1200)).toBe(true); // 2*2501 > 5*1000
    // Wide: at max_side 1600 the 3:1 aspect gate is the binding one. Exactly 3:1 is not past it; one more pixel is.
    expect(shouldSlice(3000, 1000, MAX)).toBe(false); // long == 3*short
    expect(shouldSlice(3001, 1000, MAX)).toBe(true);
  });

  it("uses the 600 px whole-image readability line exactly", () => {
    // 1080 × 2880 scales the whole picture to 1600 long, so its short side is exactly 600 px: it stays intact.
    expect(shouldSlice(1080, 2880, MAX)).toBe(false); // short*maxSide == 600*long
    expect(shouldSlice(1080, 2881, MAX)).toBe(true); // just under 600 px when scaled whole
  });

  it("uses the 1.5× max_side minimum-gain line exactly (2400 px at max_side 1600)", () => {
    // A 400 px-wide strip at 2400 long has scaled long side exactly 2400: gain gate passes (inclusive).
    expect(shouldSlice(400, 2399, MAX)).toBe(false); // 1601–2399 band must stay intact
    expect(shouldSlice(400, 2400, MAX)).toBe(true);
  });

  it("leaves ordinary photos and screens alone", () => {
    expect(shouldSlice(4032, 3024, MAX)).toBe(false);
    expect(shouldSlice(1170, 2532, MAX)).toBe(false); // 2.16:1 phone screenshot, under the tall 2.5 gate
    expect(shouldSlice(1080, 2160, MAX)).toBe(false); // 2:1
    expect(shouldSlice(0, 4000, MAX)).toBe(false);
    expect(shouldSlice(1080, 8400, 0)).toBe(false);
  });
});

describe("sliceRanges and planSlices", () => {
  it("cuts a 1080 × 8400 capture into six 1080 × 1600 slices, the last against the bottom", () => {
    expect(sliceRanges(8400, 1080, 1080, MAX)).toEqual([
      { start: 0, length: 1600 },
      { start: 1552, length: 1600 },
      { start: 3104, length: 1600 },
      { start: 4656, length: 1600 },
      { start: 6208, length: 1600 },
      { start: 6800, length: 1600 },
    ]);
    const rects = planSlices(1080, 8400, 1080, MAX);
    expect(rects.map((r) => [r.width, r.height])).toEqual(Array(6).fill([1080, 1600]));
    expect(rects.every((r) => r.sx === 0 && r.sw === 1080)).toBe(true);
  });

  it("cuts a wide picture left to right", () => {
    const rects = planSlices(8400, 1080, 1080, MAX);
    expect(rects.map((r) => r.sx)).toEqual([0, 1552, 3104, 4656, 6208, 6800]);
    expect(rects.every((r) => r.sy === 0 && r.sh === 1080 && r.sw === 1600 && r.width === 1600 && r.height === 1080)).toBe(true);
  });

  it("scales a wider source: 2160 × 16800 at 1600 is eight 1600 × 1600 slices", () => {
    // k = 1600 / 2160: Ls = 2160 source pixels, the overlap ceil(48 / k) = 65
    expect(sliceRanges(16800, 2160, 1600, MAX).map((r) => r.start)).toEqual([0, 2095, 4190, 6285, 8380, 10475, 12570, 14640]);
    expect(planSlices(2160, 16800, 1600, MAX).every((r) => r.width === 1600 && r.height === 1600 && r.sh === 2160)).toBe(true);
  });

  it("gives one piece the whole length when it fits in one", () => {
    expect(sliceRanges(2300, 1080, 720, MAX)).toEqual([{ start: 0, length: 2300 }]);
    expect(planSlices(1080, 2300, 720, MAX)).toEqual([{ sx: 0, sy: 0, sw: 1080, sh: 2300, width: 720, height: 1533 }]);
  });

  it("always overlaps neighbours by at least 48 output pixels, ends at the far edge and keeps every slice within max_side", () => {
    const sizes: [number, number][] = [];
    for (const short of [300, 719, 720, 1080, 1170, 1179, 1440, 1600, 2160, 3000])
      for (const ratio of [2.01, 2.5, 3.33, 7.77, 12.3, 40]) sizes.push([short, Math.round(short * ratio)]);
    for (const [short, long] of sizes) {
      if (!shouldSlice(short, long, MAX)) continue;
      for (const s of shortSides(Math.min(short, MAX))) {
        const k = s / short;
        const ranges = sliceRanges(long, short, s, MAX);
        const at = `${short} × ${long} at ${s}`;
        expect(ranges[0].start, at).toBe(0);
        expect(ranges.at(-1)!.start + ranges.at(-1)!.length, at).toBe(long);
        for (let i = 1; i < ranges.length; i++) {
          const overlap = ranges[i - 1].start + ranges[i - 1].length - ranges[i].start;
          expect(overlap * k, at).toBeGreaterThanOrEqual(SLICE_OVERLAP - 1e-9);
          expect(ranges[i].length, at).toBe(ranges[0].length);
        }
        for (const rect of planSlices(short, long, s, MAX)) {
          expect(rect.width, at).toBe(s);
          expect(rect.height, at).toBeLessThanOrEqual(MAX);
        }
      }
    }
  });
});

describe("shortSides and sliceSteps", () => {
  it("tries narrower sides down to 720, never below, never twice", () => {
    expect(shortSides(1080)).toEqual([1080, 864, 720]);
    expect(shortSides(1600)).toEqual([1600, 1280, 720]);
    expect(shortSides(880)).toEqual([880, 720]);
    expect(shortSides(800)).toEqual([800, 720]);
    expect(shortSides(720)).toEqual([720]);
    expect(shortSides(600)).toEqual([600]);
  });

  it("lowers the quality first, then the resolution", () => {
    expect(sliceSteps(1080)).toEqual([
      { short: 1080, quality: 0.75 },
      { short: 1080, quality: 0.6 },
      { short: 864, quality: 0.6 },
      { short: 720, quality: 0.6 },
    ]);
    expect(sliceSteps(600)).toEqual([{ short: 600, quality: 0.75 }, { short: 600, quality: 0.6 }]);
  });
});

describe("fittingPrefix", () => {
  it("takes slices in order while both the count and the bytes allow", () => {
    expect(fittingPrefix([10, 10, 10], { count: 5, bytes: 100 })).toBe(3);
    expect(fittingPrefix([10, 10, 10], { count: 2, bytes: 100 })).toBe(2);
    expect(fittingPrefix([10, 50, 10], { count: 5, bytes: 40 })).toBe(1);
    expect(fittingPrefix([10], { count: 0, bytes: 100 })).toBe(0);
  });
});

describe("chooseSlices", () => {
  /** An encoder whose slices weigh `size(rect, quality)` bytes; base64 is 4/3 of that. Records every slice it encodes. */
  function encoder(size: (rect: SliceRect, quality: number) => number) {
    const calls: { width: number; height: number; quality: number }[] = [];
    const encode: SliceEncoder = async (rect, quality) => {
      calls.push({ width: rect.width, height: rect.height, quality });
      const bytes = size(rect, quality);
      return { mime: "image/jpeg", data: "x".repeat(Math.ceil(bytes / 3) * 4), bytes };
    };
    return { encode, calls };
  }

  it("takes every slice at s0 and 0.75 when the message has room", async () => {
    const { encode, calls } = encoder(() => 300);
    const choice = await chooseSlices(1080, 8400, LIMITS, ROOM, encode);
    expect(choice).toMatchObject({ kind: "all", total: 6 });
    expect(choice?.kind === "all" && choice.slices.length).toBe(6);
    expect(calls).toEqual(Array(6).fill({ width: 1080, height: 1600, quality: 0.75 }));
  });

  it("drops to 0.6 when a slice is over image_bytes at 0.75, and gives up the first try at that slice", async () => {
    const { encode, calls } = encoder((_, q) => (q > 0.7 ? LIMITS.image_bytes + 1 : 1000));
    const choice = await chooseSlices(1080, 8400, LIMITS, ROOM, encode);
    expect(choice).toMatchObject({ kind: "all", total: 6 });
    expect(calls.filter((c) => c.quality === 0.75)).toHaveLength(1);
    expect(calls.filter((c) => c.quality === 0.6)).toHaveLength(6);
  });

  it("then narrows the slices when they are too heavy together", async () => {
    // 1080-wide slices are 1200 base64 characters each at any quality, 864-wide 800: 6 × 1200 > 6000 ≥ 5 × 800
    const { encode, calls } = encoder((rect) => (rect.width > 1000 ? 900 : 600));
    const choice = await chooseSlices(1080, 8400, LIMITS, { count: 20, bytes: 6000 }, encode);
    expect(choice).toMatchObject({ kind: "all", total: 5 });
    expect(calls.at(-1)).toEqual({ width: 864, height: 1600, quality: 0.6 });
    expect(choice?.kind === "all" && choice.slices.length).toBe(5);
  });

  it("narrows the slices when the message cannot take that many, without encoding the steps that cannot fit", async () => {
    const { encode, calls } = encoder(() => 300);
    const choice = await chooseSlices(1080, 8400, LIMITS, { count: 5, bytes: ROOM.bytes }, encode);
    expect(choice).toMatchObject({ kind: "all", total: 5 });
    expect(calls).toEqual(Array(5).fill({ width: 864, height: 1600, quality: 0.6 }));
  });

  it("sends the first slices of the last step that fit, and says how many there were", async () => {
    const { encode, calls } = encoder(() => 300);
    const choice = await chooseSlices(1080, 8400, LIMITS, { count: 3, bytes: ROOM.bytes }, encode);
    // 720 wide: Ls = 2400, the overlap 72, four slices
    expect(choice).toMatchObject({ kind: "prefix", total: 4 });
    expect(choice?.kind === "prefix" && choice.slices.length).toBe(3);
    expect(calls).toEqual(Array(3).fill({ width: 720, height: 1600, quality: 0.6 }));
  });

  it("stops the prefix at the bytes the message has left", async () => {
    const { encode } = encoder(() => 300); // 400 base64 characters each
    const choice = await chooseSlices(1080, 8400, LIMITS, { count: 20, bytes: 1000 }, encode);
    expect(choice).toMatchObject({ kind: "prefix", total: 4 });
    expect(choice?.kind === "prefix" && choice.slices.length).toBe(2);
  });

  it("reports why none fits: no picture left in the count, or not even one slice's bytes", async () => {
    const { encode: none, calls } = encoder(() => 300);
    expect(await chooseSlices(1080, 8400, LIMITS, { count: 0, bytes: ROOM.bytes }, none)).toEqual({ kind: "none", why: "count", total: 4 });
    expect(calls).toEqual([]);
    const { encode } = encoder(() => 300);
    expect(await chooseSlices(1080, 8400, LIMITS, { count: 20, bytes: 100 }, encode)).toEqual({ kind: "none", why: "bytes", total: 4 });
    const { encode: heavy } = encoder(() => LIMITS.image_bytes + 1);
    expect(await chooseSlices(1080, 8400, LIMITS, ROOM, heavy)).toEqual({ kind: "none", why: "bytes", total: 4 });
  });

  it("gives up when a slice cannot be encoded", async () => {
    expect(await chooseSlices(1080, 8400, LIMITS, ROOM, async () => null)).toBeNull();
  });

  it("cuts a wide picture into slices as tall as its short side", async () => {
    const { encode, calls } = encoder(() => 300);
    expect(await chooseSlices(8400, 1080, LIMITS, ROOM, encode)).toMatchObject({ kind: "all", total: 6 });
    expect(calls[0]).toEqual({ width: 1600, height: 1080, quality: 0.75 });
  });

  it("keeps the budget engine able to return a single piece at the narrowest side", async () => {
    // 1080 × 2300 at 720 wide is one 720 × 1533 piece. The gate (#36170) no longer routes this geometry here, but the
    // planner's one-piece result is still what an already-planned/restored single piece resolves through.
    const { encode, calls } = encoder(() => 300);
    const choice = await chooseSlices(1080, 2300, LIMITS, { count: 1, bytes: ROOM.bytes }, encode);
    expect(choice).toMatchObject({ kind: "all", total: 1 });
    expect(calls).toEqual([{ width: 720, height: 1533, quality: 0.6 }]);
  });
});
