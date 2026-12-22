// Sending the page's spans (lib/rum/rum.ts) to its manager as `spans` in POST /api/v1/telemetry/web: every
// FLUSH_MS, when BATCH are waiting, and as the page is hidden. Kept in memory only, at most MAX_QUEUED waiting and
// PER_MINUTE sent a minute; more are dropped, never retried. The answer sets the sampling ratio (`trace_ratio`, the
// server's own sampler) and can turn it all off (`enabled: false`).

/** A span as the manager takes it (extwire.WebSpan). Times in milliseconds; `start` since the Unix epoch. */
export interface WebSpan {
  trace_id: string;
  span_id: string;
  parent_id?: string;
  kind: "page" | "op" | "http" | "long_frame" | "net" | "probe";
  name: string;
  start: number;
  duration: number;
  status?: "ok" | "failed" | "timeout" | "hidden" | "cancelled";
  attrs?: Record<string, string | number>;
}

export interface SendReply {
  enabled?: boolean;
  trace_ratio?: number;
  throttled?: boolean;
}

export const FLUSH_MS = 10_000;
/** Spans in one request at most (the manager's limit). */
export const BATCH = 30;
/** A request's body at most, under the manager's 16 KB. */
export const MAX_BODY = 15_000;
export const MAX_QUEUED = 300;
export const PER_MINUTE = 300;

export interface SenderDeps {
  send(spans: WebSpan[], keepalive: boolean): Promise<SendReply>;
  now(): number;
  setTimer(fn: () => void, ms: number): unknown;
  clearTimer(t: unknown): void;
  onReply(reply: SendReply): void;
}

export class SpanSender {
  private queue: WebSpan[] = [];
  private sent: number[] = [];
  private sending = false;
  private timer: unknown = null;
  private stopped = false;
  dropped = 0;

  constructor(private deps: SenderDeps) {}

  /** Asks the manager for its ratio before there is anything to send. */
  hello() {
    void this.post([], false);
  }

  push(span: WebSpan) {
    if (this.stopped) return;
    if (this.queue.length >= MAX_QUEUED) {
      this.dropped++;
      return;
    }
    this.queue.push(span);
    if (this.queue.length >= BATCH) void this.flush();
    else if (this.timer === null) this.timer = this.deps.setTimer(() => void this.flush(), FLUSH_MS);
  }

  async flush(keepalive = false) {
    if (this.timer !== null) {
      this.deps.clearTimer(this.timer);
      this.timer = null;
    }
    if (this.stopped) return;
    if (this.sending) {
      // The page is going (pagehide, then visibilitychange, or the other way round): what is queued goes now, beside
      // the post under way, whose continuation may never run once the page has gone (#38414).
      if (keepalive) this.sendRest();
      return;
    }
    this.sending = true;
    try {
      while (this.queue.length) {
        const room = this.room();
        if (room <= 0) {
          this.dropped += this.queue.length;
          this.queue = [];
          break;
        }
        const batch = this.batch(Math.min(room, BATCH));
        if (!(await this.post(batch, keepalive))) break;
      }
    } finally {
      this.sending = false;
    }
    if (this.queue.length && this.timer === null && !this.stopped) this.timer = this.deps.setTimer(() => void this.flush(), FLUSH_MS);
  }

  stop() {
    this.stopped = true;
    if (this.timer !== null) this.deps.clearTimer(this.timer);
    this.timer = null;
    this.queue = [];
  }

  /** Everything queued, posted at once with keepalive, as far as this minute's room goes. */
  private sendRest() {
    let room = this.room();
    while (this.queue.length && room > 0) {
      const batch = this.batch(Math.min(room, BATCH));
      if (!batch.length) break;
      room -= batch.length;
      void this.post(batch, true);
    }
  }

  /** What may still go this minute. */
  private room(): number {
    const since = this.deps.now() - 60_000;
    this.sent = this.sent.filter((t) => t > since);
    return PER_MINUTE - this.sent.length;
  }

  /** Up to `most` spans from the front of the queue whose JSON fits MAX_BODY (a span too big on its own is dropped). */
  private batch(most: number): WebSpan[] {
    const out: WebSpan[] = [];
    let size = 12; // {"spans":[]}
    while (out.length < most && this.queue.length) {
      const next = JSON.stringify(this.queue[0]).length + 1;
      if (next > MAX_BODY) {
        this.queue.shift();
        this.dropped++;
        continue;
      }
      if (size + next > MAX_BODY) break;
      size += next;
      out.push(this.queue.shift()!);
    }
    return out;
  }

  private async post(spans: WebSpan[], keepalive: boolean): Promise<boolean> {
    try {
      const reply = await this.deps.send(spans, keepalive);
      const at = this.deps.now();
      spans.forEach(() => this.sent.push(at));
      this.deps.onReply(reply ?? {});
      return true;
    } catch {
      this.dropped += spans.length;
      return false;
    }
  }
}
