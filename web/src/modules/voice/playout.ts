/** How often the call reports what it played of a reply while that reply's audio plays (docs/assistant/voice.md 3.2). */
export const PLAYOUT_REPORT_MS = 500;

/** A `playout` report: what the speaker has played of the reply whose `reply{start}` carried `replyID`. */
export interface PlayoutReport {
  replyID: number;
  playedMs: number;
}

/**
 * What the speaker has actually played of the reply arriving now (feature `playout`, #33179): the audio received since
 * its `reply{start, id}` minus what the player still holds or has queued. The extension times the model's speech by
 * it instead of guessing from the audio's length. A report goes only when the position moved since the last one, or
 * when forced (before an interrupt), and never for a reply without an id or after a clear.
 */
export class PlayoutTracker {
  private replyID: number | null = null;
  private receivedS = 0;
  private lastMs = -1;

  /** A `reply{start}` with `id` (undefined: an extension without `playout`, nothing is reported). */
  begin(id: number | undefined): void {
    this.replyID = id ?? null;
    this.receivedS = 0;
    this.lastMs = -1;
  }

  /** `seconds` of the reply's audio went to the player. */
  add(seconds: number): void {
    if (this.replyID !== null && seconds > 0) this.receivedS += seconds;
  }

  /** Whether a reply is being tracked. */
  get active(): boolean {
    return this.replyID !== null;
  }

  /** The report to send now, with `pendingS` still to be heard; null when there is no reply or nothing moved. */
  report(pendingS: number, force = false): PlayoutReport | null {
    if (this.replyID === null) return null;
    const playedMs = Math.max(0, Math.round((this.receivedS - Math.max(0, pendingS)) * 1000));
    if (!force && playedMs === this.lastMs) return null;
    this.lastMs = playedMs;
    return { replyID: this.replyID, playedMs };
  }

  /** The reply was cleared, or the connection went: nothing more is reported for it. */
  reset(): void {
    this.replyID = null;
    this.receivedS = 0;
    this.lastMs = -1;
  }
}
