// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { DEFAULT_IMAGE_LIMITS } from "./image-limits";
import { fitPicture } from "./image-scale";

// jsdom's Blob cannot be read: the payload is the blob's type and size
vi.mock("./attachments", () => ({ imagePayload: async (b: Blob) => ({ mime: b.type, data: String(b.size) }) }));

// jsdom has no decoder or canvas: the picture's size comes from a stub bitmap, and a stub canvas records what was drawn
// and answers each JPEG with a blob of the size the test gives for that quality.
describe("fitPicture", () => {
  let drawn: { width: number; height: number; quality: number }[];
  let jpegBytes: (quality: number, width: number) => number;
  const bitmap = (width: number, height: number) => vi.fn(async () => ({ width, height, close: vi.fn() }));

  beforeEach(() => {
    drawn = [];
    jpegBytes = () => 300_000;
    vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation(() => ({ fillRect() {}, drawImage() {} }) as unknown as CanvasRenderingContext2D);
    vi.spyOn(HTMLCanvasElement.prototype, "toBlob").mockImplementation(function (this: HTMLCanvasElement, done: BlobCallback, _type?: string, quality?: number) {
      drawn.push({ width: this.width, height: this.height, quality: quality ?? 0 });
      done(new Blob([new Uint8Array(jpegBytes(quality ?? 0, this.width))], { type: "image/jpeg" }));
    });
  });
  afterEach(() => vi.restoreAllMocks());

  it("sends a picture within the limits as it is", async () => {
    globalThis.createImageBitmap = bitmap(1200, 800) as unknown as typeof createImageBitmap;
    const png = new Blob([new Uint8Array(2000)], { type: "image/png" });
    expect(await fitPicture(png, DEFAULT_IMAGE_LIMITS)).toEqual({ mime: "image/png", data: "2000" });
    expect(drawn).toEqual([]);
  });

  it("passes a GIF at the dimension and byte limits through as image/gif", async () => {
    const { max_side, image_bytes } = DEFAULT_IMAGE_LIMITS;
    globalThis.createImageBitmap = bitmap(max_side, 800) as unknown as typeof createImageBitmap;
    const gif = new Blob([new Uint8Array(image_bytes)], { type: "image/gif" });
    expect(await fitPicture(gif, DEFAULT_IMAGE_LIMITS)).toEqual({ mime: "image/gif", data: String(image_bytes) });
    expect(HTMLCanvasElement.prototype.toBlob).not.toHaveBeenCalled();
  });

  it.each([
    { limit: "dimensions", height: DEFAULT_IMAGE_LIMITS.max_side + 1, size: 2000 },
    { limit: "bytes", height: 1200, size: DEFAULT_IMAGE_LIMITS.image_bytes + 1 },
  ])("returns null for a GIF over the $limit limit without encoding it on canvas", async ({ height, size }) => {
    globalThis.createImageBitmap = bitmap(800, height) as unknown as typeof createImageBitmap;
    const gif = new Blob([new Uint8Array(size)], { type: "image/gif" });
    expect(await fitPicture(gif, DEFAULT_IMAGE_LIMITS)).toBeNull();
    expect(HTMLCanvasElement.prototype.toBlob).not.toHaveBeenCalled();
  });

  it("scales a camera photo to 1600 on its long side as a JPEG at 0.75", async () => {
    globalThis.createImageBitmap = bitmap(4032, 3024) as unknown as typeof createImageBitmap;
    const fit = await fitPicture(new Blob([new Uint8Array(5_000_000)], { type: "image/heic" }), DEFAULT_IMAGE_LIMITS);
    expect(fit?.mime).toBe("image/jpeg");
    expect(drawn).toEqual([{ width: 1600, height: 1200, quality: 0.75 }]);
  });

  it("compresses again, then scales to 1280, before it gives up", async () => {
    globalThis.createImageBitmap = bitmap(1000, 2000) as unknown as typeof createImageBitmap;
    jpegBytes = (quality, width) => (quality > 0.7 || width > 700 ? 4_000_000 : 1_000_000);
    const fit = await fitPicture(new Blob([new Uint8Array(9_000_000)], { type: "image/png" }), DEFAULT_IMAGE_LIMITS);
    expect(fit?.mime).toBe("image/jpeg");
    expect(drawn).toEqual([{ width: 800, height: 1600, quality: 0.75 }, { width: 800, height: 1600, quality: 0.6 }, { width: 640, height: 1280, quality: 0.6 }]);
    jpegBytes = () => 4_000_000;
    expect(await fitPicture(new Blob([new Uint8Array(9_000_000)], { type: "image/png" }), DEFAULT_IMAGE_LIMITS)).toBeNull();
  });

  it("tries the steps it is given, a PNG one without the white (#13797)", async () => {
    globalThis.createImageBitmap = bitmap(6000, 3000) as unknown as typeof createImageBitmap;
    const types: string[] = [];
    const fills = vi.fn();
    vi.mocked(HTMLCanvasElement.prototype.getContext).mockImplementation(() => ({ fillRect: fills, drawImage() {} }) as unknown as CanvasRenderingContext2D);
    vi.mocked(HTMLCanvasElement.prototype.toBlob).mockImplementation(function (this: HTMLCanvasElement, done: BlobCallback, type?: string, quality?: number) {
      types.push(type ?? "");
      drawn.push({ width: this.width, height: this.height, quality: quality ?? 0 });
      done(new Blob([new Uint8Array(type === "image/png" ? 2_000_000 : 900_000)], { type: type ?? "image/png" }));
    });
    const limits = { image_bytes: 1024 * 1024, max_side: 4096 };
    const fit = await fitPicture(new Blob([new Uint8Array(3_000_000)], { type: "image/png" }), limits, [{ side: 4096, png: true }, { side: 2560, quality: 0.8 }]);
    expect(fit).toEqual({ mime: "image/jpeg", data: "900000" });
    expect(types).toEqual(["image/png", "image/jpeg"]);
    expect(drawn).toEqual([{ width: 4096, height: 2048, quality: 0 }, { width: 2560, height: 1280, quality: 0.8 }]);
    expect(fills).toHaveBeenCalledTimes(1);
  });

  describe("a long picture given a message's room (#35106)", () => {
    const room = { count: 20, bytes: 31 * 1024 * 1024 };
    const png = (size = 900_000) => new Blob([new Uint8Array(size)], { type: "image/png" });

    it("cuts a 1080 × 8400 capture into six 1080 × 1600 JPEG slices at 0.75, in order", async () => {
      globalThis.createImageBitmap = bitmap(1080, 8400) as unknown as typeof createImageBitmap;
      const sources: number[][] = [];
      vi.mocked(HTMLCanvasElement.prototype.getContext).mockImplementation(() => ({
        fillRect() {},
        drawImage: (_b: unknown, ...a: number[]) => sources.push(a),
      }) as unknown as CanvasRenderingContext2D);
      const fit = await fitPicture(png(), DEFAULT_IMAGE_LIMITS, undefined, room);
      expect(fit).toMatchObject({ mime: "image/jpeg", sliceTotal: 6 });
      expect(fit && "slices" in fit && fit.slices?.length).toBe(6);
      expect(drawn).toEqual(Array(6).fill({ width: 1080, height: 1600, quality: 0.75 }));
      expect(sources.map((a) => a[1])).toEqual([0, 1552, 3104, 4656, 6208, 6800]);
      expect(sources[5]).toEqual([0, 6800, 1080, 1600, 0, 0, 1080, 1600]);
    });

    it("sends only the first slices when the message has too little room, and none when it has none", async () => {
      globalThis.createImageBitmap = bitmap(1080, 8400) as unknown as typeof createImageBitmap;
      const fit = await fitPicture(png(), DEFAULT_IMAGE_LIMITS, undefined, { ...room, count: 3 });
      expect(fit).toMatchObject({ sliceTotal: 4 });
      expect(fit && "slices" in fit && fit.slices?.length).toBe(3);
      expect(drawn).toEqual(Array(3).fill({ width: 720, height: 1600, quality: 0.6 }));
      expect(await fitPicture(png(), DEFAULT_IMAGE_LIMITS, undefined, { ...room, count: 0 })).toEqual({ overflow: "count", sliceTotal: 4 });
    });

    it("scales a moderately long capture whole even when a slice room is given (#36170)", async () => {
      // 1080 × 2300 is only 2.13:1, under the tall 2.5 gate, so it takes the ordinary scaling path, not slices.
      globalThis.createImageBitmap = bitmap(1080, 2300) as unknown as typeof createImageBitmap;
      const fit = await fitPicture(png(), DEFAULT_IMAGE_LIMITS, undefined, { ...room, count: 1 });
      expect(fit).toEqual({ mime: "image/jpeg", data: "300000" });
      expect(drawn).toEqual([{ width: 751, height: 1600, quality: 0.75 }]);
    });

    it.each([
      { what: "a camera photo", width: 4032, height: 3024 },
      { what: "a picture exactly twice as tall as wide", width: 1000, height: 2000 },
      { what: "a moderate landscape diagram", width: 1800, height: 850 },
      { what: "an ultrawide diagram under the 3:1 gate", width: 2560, height: 1080 },
      { what: "a moderately tall capture under the 2.5 gate", width: 1080, height: 2600 },
      { what: "a strip already within max_side", width: 600, height: 1500 },
    ])("leaves $what on the ordinary path", async ({ width, height }) => {
      globalThis.createImageBitmap = bitmap(width, height) as unknown as typeof createImageBitmap;
      const file = png(5_000_000);
      const plain = await fitPicture(file, DEFAULT_IMAGE_LIMITS);
      const plainDrawn = [...drawn];
      drawn.length = 0;
      expect(await fitPicture(file, DEFAULT_IMAGE_LIMITS, undefined, room)).toEqual(plain);
      expect(drawn).toEqual(plainDrawn);
    });

    it("scales a long picture whole without a room, and keeps a long GIF for a file", async () => {
      globalThis.createImageBitmap = bitmap(1080, 8400) as unknown as typeof createImageBitmap;
      expect(await fitPicture(png(), DEFAULT_IMAGE_LIMITS)).toEqual({ mime: "image/jpeg", data: "300000" });
      expect(drawn).toEqual([{ width: 206, height: 1600, quality: 0.75 }]);
      const gif = new Blob([new Uint8Array(2000)], { type: "image/gif" });
      expect(await fitPicture(gif, DEFAULT_IMAGE_LIMITS, undefined, room)).toBeNull();
    });
  });

  it("gives up on a picture the page cannot read", async () => {
    globalThis.createImageBitmap = vi.fn(async () => Promise.reject(new Error("unsupported"))) as unknown as typeof createImageBitmap;
    expect(await fitPicture(new Blob([new Uint8Array(10)], { type: "image/heic" }), DEFAULT_IMAGE_LIMITS)).toBeNull();
  });
});
