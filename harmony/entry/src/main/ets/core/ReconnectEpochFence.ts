// A local generation is independent of the Hub's optional writer watermark.
// Reusing a scope (A -> B -> A) must never resurrect an old request.
export interface ReconnectEpoch {
  readonly scope: string;
  readonly epoch: number;
  readonly writerFloorAtDispatch: number;
}

export class ReconnectEpochFence {
  private owner: ReconnectEpoch = { scope: '', epoch: 0, writerFloorAtDispatch: 0 };
  private buffered: boolean = false;
  onInvalidateBuffer?: () => void;

  // A completed earlier read can outlive its HTTP request in a transcript's
  // prefetch slot. Invalidate that owner synchronously, before another merge.
  noteEarlierPage(): void { this.buffered = true; }

  private invalidateBuffer(): void {
    if (!this.buffered) return;
    this.buffered = false;
    this.onInvalidateBuffer?.();
  }

  capture(): ReconnectEpoch { return this.owner; }

  advance(scope: string = this.owner.scope): ReconnectEpoch {
    this.owner = { scope: scope, epoch: this.owner.epoch + 1,
      writerFloorAtDispatch: scope === this.owner.scope ? this.owner.writerFloorAtDispatch : 0 };
    this.invalidateBuffer();
    return this.owner;
  }

  current(ticket: ReconnectEpoch): boolean {
    return ticket.scope === this.owner.scope && ticket.epoch === this.owner.epoch;
  }

  // Check local ownership first: even a very large writer value from an old
  // callback must not poison the current scope. Missing never lowers the floor.
  accepts(ticket: ReconnectEpoch, writer?: Object): boolean {
    if (!this.current(ticket)) return false;
    const floor = this.owner.writerFloorAtDispatch;
    if (writer === undefined) return ticket.writerFloorAtDispatch === floor;
    return typeof writer === 'number' && Number.isSafeInteger(writer as number) && (writer as number) >= floor;
  }

  admit(ticket: ReconnectEpoch, writer?: Object): boolean {
    if (!this.accepts(ticket, writer)) return false;
    if (typeof writer === 'number' && (writer as number) > this.owner.writerFloorAtDispatch) {
      // Replace, never mutate: in-flight reads retain the floor they started with.
      this.owner = { scope: ticket.scope, epoch: ticket.epoch, writerFloorAtDispatch: writer as number };
      this.invalidateBuffer();
    }
    return true;
  }
}
