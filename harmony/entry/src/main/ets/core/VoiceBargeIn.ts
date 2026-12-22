/**
 * Local full-duplex barge-in detector, unscaled PCM16 RMS metering, and echo-cancellation
 * capability signaling (`#33206`, `#33179`).
 * Mirrors `apple/Persona/Voice/VoiceUplink.swift` (`VoiceBargeIn`) and
 * `web/src/modules/voice/barge-in.ts` (`LocalBargeIn`).
 */

/** Frame RMS (0..1 of full scale) indicating user speech: 300 / 32768 (~-40 dBFS). */
export const VOICE_BARGE_RMS: number = 300 / 32768;
/** Margin above the rolling noise floor (~6 dB). */
export const VOICE_BARGE_FLOOR_MARGIN: number = 2;
/** Rolling lookback window for the noise floor, in seconds of captured audio. */
export const VOICE_BARGE_FLOOR_SECONDS: number = 6;
/** Sustained user speech required while armed before cutting voice playback locally. */
export const VOICE_BARGE_MIN_MS: number = 300;
/** Maximum inter-word pause tolerated within one barge-in stretch. */
export const VOICE_BARGE_GAP_MS: number = 120;
/** Maximum duration to drop stale in-flight PCM after a local interrupt if no `clear` or new `reply{start}` arrives. */
export const VOICE_PCM_CUT_MAX_MS: number = 2000;

/** Computes unscaled RMS (0..1) over all complete signed 16-bit little-endian PCM samples. */
export function computePcm16RawRms(pcm: Uint8Array): number {
  const samples = Math.floor(pcm.length / 2);
  if (samples <= 0) return 0;
  let sumSq = 0;
  for (let i = 0; i < samples; i += 1) {
    let val = (pcm[i * 2 + 1] << 8) | pcm[i * 2];
    if (val >= 0x8000) val -= 0x10000;
    const norm = val / 32768;
    sumSq += norm * norm;
  }
  return Math.sqrt(sumSq / samples);
}

/** Builds the protocol frame notifying the voice extension of updated echo-cancellation state. */
export function buildVoiceAudioCapabilitiesFrame(echoCancellation: boolean): Record<string, Object> {
  return {
    type: 'audio_capabilities',
    echo_cancellation: echoCancellation
  };
}

/**
 * Rolling energy-based local barge-in detector.
 * Noise-floor tracking stays active even while unarmed so calibration is ready when playback begins.
 */
export class LocalVoiceBargeIn {
  private voicedMs: number = 0;
  private gapMs: number = 0;
  private lows: number[] = [];
  private secondMs: number = 0;

  push(rms: number, ms: number, armed: boolean): boolean {
    const duration = Number.isFinite(ms) && ms > 0 ? ms : 0;
    const hasVoice = this.isVoice(rms, duration);
    if (!armed) {
      this.reset();
      return false;
    }
    if (hasVoice) {
      // Exact parity with apple/Persona/Voice/VoiceUplink.swift (`voiced += silent + seconds`)
      // and web/src/modules/voice/barge-in.ts (`this.voicedMs += this.gapMs + ms`), matching gate.go.
      this.voicedMs += this.gapMs + duration;
      this.gapMs = 0;
    } else if (this.voicedMs > 0) {
      this.gapMs += duration;
      if (this.gapMs > VOICE_BARGE_GAP_MS) {
        this.reset();
      }
    }
    if (this.voicedMs < VOICE_BARGE_MIN_MS - 1e-6) return false;
    this.reset();
    return true;
  }

  /** Clears the current barge-in streak while retaining the calibrated noise floor. */
  reset(): void {
    this.voicedMs = 0;
    this.gapMs = 0;
  }

  /** Clears both the active streak and the rolling noise floor (for a fresh call). */
  resetAll(): void {
    this.reset();
    this.lows = [];
    this.secondMs = 0;
  }

  isVoice(rms: number, ms: number): boolean {
    const level = Number.isFinite(rms) && rms > 0 ? rms : 0;
    if (this.lows.length === 0 || this.secondMs >= 1000) {
      this.lows.push(level);
      if (this.lows.length > VOICE_BARGE_FLOOR_SECONDS) {
        this.lows.shift();
      }
      this.secondMs = 0;
    } else if (level < this.lows[this.lows.length - 1]) {
      this.lows[this.lows.length - 1] = level;
    }
    this.secondMs += ms;
    let floor = 0;
    if (this.lows.length === VOICE_BARGE_FLOOR_SECONDS) {
      floor = this.lows[0];
      for (let i = 1; i < this.lows.length; i += 1) {
        if (this.lows[i] < floor) floor = this.lows[i];
      }
    }
    return level > VOICE_BARGE_RMS && level > VOICE_BARGE_FLOOR_MARGIN * floor;
  }
}
