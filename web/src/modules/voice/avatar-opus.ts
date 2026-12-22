// WebCodecs Opus decoder for the voice avatar's lip-synced speech (docs/assistant/voice.md 5.13).
// Decodes `0x02` Opus packets into mono Float32 PCM stamped with their presentation time so they feed
// directly into BrowserVoiceAudio's existing jitter buffer, pts-anchored pause handling, and generation-aware `clear`.
import type { AvatarMediaStamp, AvatarOpusPacket } from "./avatar-wire";

export const AVATAR_OPUS_SAMPLE_RATE = 48000;
export const AVATAR_OPUS_CHANNELS = 1;
const MAX_PENDING_AUDIO = 256;

/** Subset of WebCodecs AudioData needed to copy mono Float32 samples and release resources. */
export interface DecodedAudioChunk {
  readonly format: AudioSampleFormat | null;
  readonly sampleRate: number;
  readonly numberOfFrames: number;
  readonly numberOfChannels: number;
  readonly timestamp: number;
  copyTo(destination: AllowSharedBufferSource, options: AudioDataCopyToOptions): void;
  close(): void;
}

/** Subset of WebCodecs AudioDecoder used here (real browser AudioDecoder or a test fake). */
export interface OpusDecoderLike {
  readonly state: string;
  configure(config: AudioDecoderConfig): void;
  decode(chunk: { type: "key"; timestamp: number; data: Uint8Array<ArrayBuffer> }): void;
  reset(): void;
  close(): void;
}

export type OpusDecoderMaker = (
  output: (data: DecodedAudioChunk) => void,
  error: (err: unknown) => void,
) => OpusDecoderLike;

/** Interface used by VoiceConversation so tests can substitute a fake decoder. */
export interface AvatarOpusDecoding {
  decode(packet: AvatarOpusPacket): void;
  reset(): void;
  close(): void;
}

export const webCodecsOpusDecoder: OpusDecoderMaker = (output, error) => {
  const d = new AudioDecoder({ output: (data) => output(data), error: (e) => error(e) });
  return {
    get state() {
      return d.state;
    },
    configure: (c) => d.configure(c),
    decode: (c) => d.decode(new EncodedAudioChunk(c)),
    reset: () => d.reset(),
    close: () => d.close(),
  };
};

/** Extracts channel 0 as a Float32Array from any WebCodecs AudioData format. */
export function extractMonoFloat32(data: DecodedAudioChunk): Float32Array<ArrayBuffer> {
  const frames = data.numberOfFrames;
  if (frames <= 0) return new Float32Array(0);
  const fmt = data.format;
  if (fmt === "f32-planar") {
    const out = new Float32Array(frames);
    data.copyTo(out, { planeIndex: 0, format: "f32-planar" });
    return out;
  }
  const channels = Math.max(1, data.numberOfChannels);
  if (fmt === "f32" || !fmt) {
    if (channels === 1) {
      const out = new Float32Array(frames);
      data.copyTo(out, { planeIndex: 0, format: "f32" });
      return out;
    }
    const interleaved = new Float32Array(frames * channels);
    data.copyTo(interleaved, { planeIndex: 0, format: "f32" });
    const out = new Float32Array(frames);
    for (let i = 0; i < frames; i++) out[i] = interleaved[i * channels]!;
    return out;
  }
  // Request f32-planar conversion when available, else decode s16 fallback.
  try {
    const out = new Float32Array(frames);
    data.copyTo(out, { planeIndex: 0, format: "f32-planar" });
    return out;
  } catch {
    if (fmt === "s16-planar") {
      const s16 = new Int16Array(frames);
      data.copyTo(s16, { planeIndex: 0, format: "s16-planar" });
      const out = new Float32Array(frames);
      for (let i = 0; i < frames; i++) out[i] = s16[i]! / 32768;
      return out;
    }
    const s16 = new Int16Array(frames * channels);
    data.copyTo(s16, { planeIndex: 0, format: "s16" });
    const out = new Float32Array(frames);
    for (let i = 0; i < frames; i++) out[i] = s16[i * channels]! / 32768;
    return out;
  }
}

export class AvatarOpusDecoder implements AvatarOpusDecoding {
  private decoder: OpusDecoderLike | null = null;
  private configured = false;
  private closed = false;
  private epoch = 0;
  private pending: { stamp: AvatarMediaStamp; epoch: number }[] = [];
  private failures = 0;

  constructor(
    private readonly onAudio: (samples: Float32Array<ArrayBuffer>, rate: number, stamp: AvatarMediaStamp) => void,
    private readonly makeDecoder: OpusDecoderMaker = webCodecsOpusDecoder,
    private readonly log: (line: string) => void = (line) => console.debug(line),
  ) {}

  decode(packet: AvatarOpusPacket): void {
    if (this.closed || packet.data.byteLength === 0) return;
    if (!this.ensureConfigured()) return;
    const entry = { stamp: packet.stamp, epoch: this.epoch };
    if (this.pending.length >= MAX_PENDING_AUDIO) {
      // A stalled decoder: drop what is in flight rather than let a discarded entry shift every later output.
      this.recordFailure();
      this.reset();
      if (!this.ensureConfigured()) return;
      entry.epoch = this.epoch;
    }
    this.pending.push(entry);
    try {
      this.decoder!.decode({ type: "key", timestamp: packet.stamp.ptsUs, data: packet.data });
    } catch {
      // The reset below discards everything in flight: their pending entries must go with it.
      this.recordFailure();
      this.reset();
    }
  }

  /** Flushes queued Opus chunks on `clear` or reconnect so no cut speech leaks out afterwards. */
  reset(): void {
    this.epoch++;
    this.pending = [];
    this.resetDecoder();
  }

  /** Releases the underlying WebCodecs AudioDecoder permanently. */
  close(): void {
    if (this.closed) return;
    this.closed = true;
    this.epoch++;
    this.pending = [];
    this.configured = false;
    const d = this.decoder;
    this.decoder = null;
    if (d && d.state !== "closed") {
      try {
        d.close();
      } catch {
        // already closed
      }
    }
  }

  private ensureConfigured(): boolean {
    if (this.decoder && this.decoder.state === "closed") {
      this.decoder = null;
      this.configured = false;
    }
    if (!this.decoder) {
      const dec = this.makeDecoder(
        (data) => this.handleOutput(dec, data),
        () => this.handleError(dec),
      );
      this.decoder = dec;
      this.configured = false;
    }
    if (!this.configured) {
      try {
        this.decoder.configure({
          codec: "opus",
          sampleRate: AVATAR_OPUS_SAMPLE_RATE,
          numberOfChannels: AVATAR_OPUS_CHANNELS,
        });
        this.configured = true;
      } catch {
        this.recordFailure();
        const failed = this.decoder;
        this.decoder = null;
        if (failed && failed.state !== "closed") {
          try {
            failed.close();
          } catch {
            // already closed
          }
        }
        return false;
      }
    }
    return true;
  }

  private handleOutput(from: OpusDecoderLike, data: DecodedAudioChunk): void {
    try {
      if (this.closed || from !== this.decoder) return;
      // WebCodecs AudioDecoder for Opus outputs strictly FIFO in arrival order and in Chrome stamps
      // AudioData.timestamp from firstInput + cumulative decoded frames (with occasional -1 us rounding)
      // rather than echoing packet.stamp.ptsUs. Take an exact timestamp match when present (resyncing a
      // browser that echoes timestamps if it ever drops an output silently), else fall back to the head.
      const meta = this.takePending(data.timestamp);
      if (!meta || meta.epoch !== this.epoch) return;
      const samples = extractMonoFloat32(data);
      const rate = data.sampleRate || AVATAR_OPUS_SAMPLE_RATE;
      if (samples.length === 0) return;

      this.onAudio(samples, rate, meta.stamp);
    } finally {
      try {
        data.close();
      } catch {
        // already closed
      }
    }
  }

  private takePending(timestamp: number): { stamp: AvatarMediaStamp; epoch: number } | undefined {
    while (this.pending.length > 0 && this.pending[0]!.epoch !== this.epoch) {
      this.pending.shift();
    }
    if (this.pending.length === 0) return undefined;
    if (Number.isFinite(timestamp)) {
      const idx = this.pending.findIndex((e) => e.epoch === this.epoch && e.stamp.ptsUs === timestamp);
      if (idx >= 0) {
        const hit = this.pending[idx]!;
        this.pending.splice(0, idx + 1);
        return hit;
      }
    }
    return this.pending.shift();
  }

  private handleError(from: OpusDecoderLike): void {
    if (this.closed || from !== this.decoder) return;
    this.recordFailure();
    this.pending = [];
    this.configured = false;
    try {
      from.close();
    } catch {
      // already closed
    }
    this.decoder = null;
  }

  private resetDecoder(): void {
    const d = this.decoder;
    this.configured = false;
    if (!d) return;
    if (d.state === "closed") {
      this.decoder = null;
      return;
    }
    try {
      d.reset();
    } catch {
      try {
        d.close();
      } catch {
        // already closed
      }
      this.decoder = null;
    }
  }

  private recordFailure(): void {
    this.failures++;
    if (this.failures % 100 === 1) {
      this.log(`[voice] avatar opus decode error (${this.failures} so far)`);
    }
  }
}
