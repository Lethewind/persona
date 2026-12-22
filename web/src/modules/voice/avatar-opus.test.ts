// Tests that FIFO matching of decoded Opus packets never shifts a later packet onto another packet's gen/pts.
// The fake behaves like Chrome's WebCodecs AudioDecoder: decode() queues work, outputs arrive later in order with
// Chrome's rewritten timestamps (first input + cumulative frames), reset() discards in-flight work, and an error
// closes the decoder and fires the error callback.
import { describe, expect, it } from "vitest";
import { AvatarOpusDecoder, type DecodedAudioChunk, type OpusDecoderLike } from "./avatar-opus";
import type { AvatarMediaStamp } from "./avatar-wire";

class ChromeLikeOpus implements OpusDecoderLike {
  state = "unconfigured";
  inflight: number[] = [];
  base: number | null = null;
  frames = 0;
  throwNext = false;
  static source = -1;

  constructor(
    private readonly output: (d: DecodedAudioChunk) => void,
    private readonly error: (e: unknown) => void,
  ) {}

  configure(): void {
    this.state = "configured";
  }

  decode(chunk: { timestamp: number }): void {
    if (this.state !== "configured") throw new DOMException("not configured", "InvalidStateError");
    if (this.throwNext) {
      this.throwNext = false;
      throw new TypeError("decode failed synchronously");
    }
    if (this.base === null) this.base = chunk.timestamp;
    this.inflight.push(chunk.timestamp);
  }

  /** Delivers up to `n` queued outputs, in arrival order. */
  drain(n = Infinity): void {
    while (n-- > 0 && this.inflight.length > 0 && this.state === "configured") {
      ChromeLikeOpus.source = this.inflight.shift()!;
      const ts = this.base! + Math.floor((this.frames * 1_000_000) / 48000);
      this.frames += 960;
      this.output({
        format: "f32-planar",
        sampleRate: 48000,
        numberOfFrames: 960,
        numberOfChannels: 1,
        timestamp: ts,
        copyTo(dest) {
          new Float32Array((dest as ArrayBufferView).buffer, (dest as ArrayBufferView).byteOffset, 960).fill(0.1);
        },
        close() {},
      });
    }
  }

  reset(): void {
    this.inflight = [];
    this.base = null;
    this.frames = 0;
    this.state = "unconfigured";
  }

  close(): void {
    this.inflight = [];
    this.state = "closed";
  }

  fail(): void {
    this.inflight = [];
    this.state = "closed";
    this.error(new DOMException("Decoding error.", "EncodingError"));
  }
}

function rig() {
  const decoders: ChromeLikeOpus[] = [];
  const heard: AvatarMediaStamp[] = [];
  const sources: number[] = [];
  const opus = new AvatarOpusDecoder(
    (_s, _r, stamp) => {
      heard.push(stamp);
      sources.push(ChromeLikeOpus.source);
    },
    (output, error) => {
      const d = new ChromeLikeOpus(output, error);
      decoders.push(d);
      return d;
    },
    () => {},
  );
  const send = (gen: number, ...ptsMs: number[]) => {
    for (const p of ptsMs) opus.decode({ stamp: { gen, ptsUs: p * 1000 }, data: new Uint8Array([0xfc, 1, 2]) });
  };
  const cur = () => decoders[decoders.length - 1]!;
  const ms = () => heard.map((s) => `${s.gen}:${s.ptsUs / 1000}`);
  /** Heard chunks whose label is not the packet the decoder actually produced them from. */
  const mislabeled = () =>
    heard
      .filter((st, k) => st.ptsUs !== sources[k])
      .map((st, k) => `${st.ptsUs / 1000} from ${sources[k]! / 1000}`);
  return { opus, decoders, heard, send, cur, ms, mislabeled };
}

describe("AvatarOpusDecoder FIFO matching", () => {
  it("keeps labels across contiguous speech, a DTX pause, and a second reply without a clear", () => {
    const r = rig();
    r.send(1, 500, 520, 540, 1060, 1080);
    r.cur().drain();
    r.send(2, 9000, 9020);
    r.cur().drain();
    expect(r.ms()).toEqual(["1:500", "1:520", "1:540", "1:1060", "1:1080", "2:9000", "2:9020"]);
  });

  it("loses only in-flight packets on a decoder error mid-reply; later packets keep their own gen/pts", () => {
    const r = rig();
    r.send(1, 0, 20, 40, 60, 80);
    r.cur().drain(2);
    r.cur().fail();
    r.send(1, 100, 120, 140);
    expect(r.decoders).toHaveLength(2);
    r.cur().drain();
    expect(r.ms()).toEqual(["1:0", "1:20", "1:100", "1:120", "1:140"]);
  });

  it("handles a clear (reset) mid-reply with packets in flight, then the next reply", () => {
    const r = rig();
    r.send(1, 0, 20, 40, 60);
    r.cur().drain(1);
    r.opus.reset();
    r.send(2, 2000, 2020, 2040);
    r.cur().drain();
    expect(r.ms()).toEqual(["1:0", "2:2000", "2:2020", "2:2040"]);
  });

  it("handles a /ws reconnect where gen restarts at 1 and pts near 0", () => {
    const r = rig();
    r.send(3, 61_000, 61_020, 61_040);
    r.cur().drain(1);
    r.opus.reset();
    r.send(1, 0, 20, 40);
    r.cur().drain();
    expect(r.ms()).toEqual(["3:61000", "1:0", "1:20", "1:40"]);
  });

  it("resets pending state when decode() throws while earlier packets are in flight", () => {
    const r = rig();
    r.send(1, 0, 20, 40, 60, 80);
    r.cur().throwNext = true;
    r.send(1, 100);
    r.send(1, 120, 140, 160);
    r.cur().drain();
    expect(r.mislabeled().slice(0, 3)).toEqual([]);
    expect(r.ms()).toEqual(["1:120", "1:140", "1:160"]);
  });

  it("resets a stalled decoder before pending overflow so no output is heard under another packet's pts", () => {
    const r = rig();
    const pts: number[] = [];
    for (let i = 0; i < 300; i++) pts.push(i * 20);
    r.send(1, ...pts);
    r.cur().drain();
    expect(r.mislabeled().slice(0, 3)).toEqual([]);
  });

  it("resyncs via exact timestamp match if a timestamp-echoing browser silently drops an output", () => {
    const heard: AvatarMediaStamp[] = [];
    const inflight: number[] = [];
    let emit: ((d: DecodedAudioChunk) => void) | null = null;
    const opus = new AvatarOpusDecoder(
      (_s, _r, stamp) => heard.push(stamp),
      (output) => {
        emit = output;
        return {
          state: "configured",
          configure() {},
          decode(c) {
            inflight.push(c.timestamp);
          },
          reset() {
            inflight.length = 0;
          },
          close() {
            inflight.length = 0;
          },
        };
      },
      () => {},
    );
    const deliver = (ts: number) => {
      emit!({
        format: "f32-planar",
        sampleRate: 48000,
        numberOfFrames: 960,
        numberOfChannels: 1,
        timestamp: ts,
        copyTo(dest) {
          new Float32Array((dest as ArrayBufferView).buffer, (dest as ArrayBufferView).byteOffset, 960).fill(0.1);
        },
        close() {},
      });
    };
    for (const p of [0, 20, 40, 60, 80]) {
      opus.decode({ stamp: { gen: 1, ptsUs: p * 1000 }, data: new Uint8Array([0xfc, 1, 2]) });
    }
    // Emit 0, silently skip 20, then emit 40, 60, 80 with echoed timestamps: exact match discards skipped 20 and resyncs.
    deliver(0);
    deliver(40_000);
    deliver(60_000);
    deliver(80_000);
    expect(heard.map((s) => `${s.gen}:${s.ptsUs / 1000}`)).toEqual(["1:0", "1:40", "1:60", "1:80"]);
  });

  it("closes the underlying AudioDecoder when configure() throws instead of leaking it", () => {
    const created: { closed: boolean; state: string }[] = [];
    const opus = new AvatarOpusDecoder(
      () => {},
      () => {
        const entry = { closed: false, state: "unconfigured" };
        created.push(entry);
        return {
          get state() {
            return entry.state;
          },
          configure() {
            throw new DOMException("unsupported codec", "NotSupportedError");
          },
          decode() {},
          reset() {},
          close() {
            entry.closed = true;
            entry.state = "closed";
          },
        };
      },
      () => {},
    );

    opus.decode({ stamp: { gen: 1, ptsUs: 0 }, data: new Uint8Array([0xfc, 1, 2]) });
    opus.decode({ stamp: { gen: 1, ptsUs: 20_000 }, data: new Uint8Array([0xfc, 1, 2]) });

    expect(created).toHaveLength(2);
    expect(created.every((d) => d.closed)).toBe(true);
  });
});
