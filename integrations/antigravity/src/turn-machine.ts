// Pure turn-lifecycle state machine for the Antigravity runtime.
//
// This module is the single deterministic owner of the foreground / background /
// yielded lifecycle transitions for one agy turn cycle. It performs no IO, reads no
// clock and owns no randomness: the runtime executor supplies evidence (transcript
// alignment, active work, timings) and applies the returned effect directives.
//
// The same transition functions are driven by the deterministic property suite in
// test/turn-machine-property.test.js, so the invariants verified there are the ones
// production relies on.

export const BG_WAIT_GRACE_MS = 5_000;

/**
 * Side effects the IO executor must perform after a transition. The machine only
 * decides *that* they are required; runtime.js owns file writes, ACP calls and the
 * live-tracker handle.
 */
export type LifecycleEffect =
  | "clearSettledTurn"
  | "clearCompletionMarker"
  | "clearBackgroundSettleCache"
  | "commitLiveText"
  | "rebuildLiveTracker"
  | "endLiveTracker"
  | "streamEnd"
  | "clearStaleWorking"
  | "markLiveOwner"
  | "clearPromptFailures"
  | "parkQueue"
  | "markStaleWorking"
  | "releaseNativePrompt"
  | "sessionsChanged";

/**
 * The subset of a runtime `turn` object that carries the cross-cycle settle latch.
 * Every field here is a plain scalar the machine may atomically move.
 */
export interface SettleLatch {
  /** Ordinal of the latest confirmed explicit input (the active cycle identity). */
  inputCount: number;
  /** Step index at which the previous foreground was background-settled; sticky latch. */
  bgSettledIndex?: number;
  /** Floor cursor remembered from the last bg settle so the old reply is not reselected. */
  lastBgReplyIndex?: number;
  /** True when the turn was yielded as unknown/stale rather than settled. */
  yielded: boolean;
  /** Timestamp (logical clock) at which the latest prompt reply ended. */
  latestPromptEndedAt?: number;
  /** Timestamp (logical clock) of the last foreground activity. Also the quiet/grace anchor. */
  foregroundAt: number;
  /**
   * Stable anchor for the global foreground hard cap (16-minute limit). It tracks
   * genuine foreground activity but is NOT moved by a steer: steering a still-open
   * prompt must never extend the hard deadline (#35511 regression guard).
   */
  hardLimitAt?: number;
  /** Timestamp of the last foreground work (thought/tool/stream progress). */
  foregroundWorkAt?: number;
  /** Current streamed foreground text (empty when no stream is present). */
  streamingText: string;
  cancelled: boolean;
  failed: boolean;
  pendingDetach: boolean;
  /** Truthy while compaction bookkeeping is active (object in runtime, boolean here). */
  compaction?: unknown;
}

/** Normalized foreground-work evidence computed from transcript / live state. */
export interface ForegroundWork {
  activeThought: boolean;
  pendingThought: boolean;
  runningToolCalls: number;
}

export function foregroundWorkActive(work: ForegroundWork): boolean {
  return work.activeThought || work.pendingThought || work.runningToolCalls > 0;
}

/** A foreground cycle is released to the UI when it was bg-settled or yielded. */
export function isReleased(s: Pick<SettleLatch, "yielded" | "bgSettledIndex">): boolean {
  return s.yielded || s.bgSettledIndex !== undefined;
}

/**
 * The hard guard that blocks every foreground settle. This is the single predicate
 * behind `completionDue` / `pollForegroundTurn`; the sticky `bgSettledIndex` latch is
 * part of it so a settled cycle cannot settle twice before a new input wakes it.
 */
export function canSettleCycle(s: SettleLatch): boolean {
  return s.bgSettledIndex === undefined && !s.failed && !s.cancelled &&
    !s.pendingDetach && !s.compaction;
}

/**
 * Atomically confirm a steered input into the still-open native prompt and open a new
 * foreground cycle.
 *
 * The `inputCount` advance and the reset of every previous-cycle settle residue happen
 * in one transition, so a downstream callback ordering cannot leave a stale
 * `bgSettledIndex` (the #35511 false-working / queue-blocking defect). Returns the IO
 * directives the executor must apply in order.
 */
export function steerSent(s: SettleLatch, now: number): LifecycleEffect[] {
  s.inputCount += 1;
  // Remember the old settle floor before dropping the latch so the stale reply cannot be
  // selected again for the new cycle.
  if (s.bgSettledIndex !== undefined) s.lastBgReplyIndex = s.bgSettledIndex;
  // Atomically clear the previous cycle's background-settle latch and yield state.
  s.bgSettledIndex = undefined;
  s.yielded = false;
  s.latestPromptEndedAt = undefined;
  // Restart the silence/grace window at the confirmed injection; the new reply must earn
  // its own quiet period instead of inheriting Turn 1's age. The hard-cap anchor
  // (`hardLimitAt`) is deliberately left untouched so a steer cannot extend the global
  // foreground deadline.
  s.foregroundAt = now;
  return [
    "clearSettledTurn",
    "clearCompletionMarker",
    "clearBackgroundSettleCache",
    "clearPromptFailures",
    "rebuildLiveTracker",
    "sessionsChanged",
  ];
}

/**
 * Foreground activity observed from an export / stream callback (`markForeground`).
 * Reopens a bg-settled or yielded cycle. When the bg-settle latch is cleared the
 * executor must commit the already-streamed text *before* the machine clears the
 * streaming buffer; that ordering is represented by the returned `commitLiveText`
 * directive preceding the state reset.
 */
export function markForegroundActivity(
  s: SettleLatch & { foregroundWorkAt?: number },
  at: number,
  work: boolean,
): LifecycleEffect[] {
  const effects: LifecycleEffect[] = [];
  if (s.latestPromptEndedAt !== undefined && at > s.latestPromptEndedAt) {
    s.latestPromptEndedAt = undefined;
  }
  s.foregroundAt = at;
  // Genuine foreground activity refreshes the hard-cap anchor (the historical phase
  // semantics), but the steer transition is the only one that restarts foregroundAt
  // without moving hardLimitAt.
  s.hardLimitAt = at;
  if (work) s.foregroundWorkAt = at;
  if (!s.yielded && s.bgSettledIndex === undefined) return effects;

  if (s.bgSettledIndex !== undefined) {
    // The executor commits turn.streamingText while it still holds the prior reply.
    effects.push("commitLiveText");
    s.lastBgReplyIndex = s.bgSettledIndex;
    s.bgSettledIndex = undefined;
    effects.push("clearSettledTurn", "clearCompletionMarker", "clearBackgroundSettleCache");
  }
  const wasYielded = s.yielded;
  s.yielded = false;
  if (wasYielded) effects.push("clearStaleWorking", "markLiveOwner");
  effects.push("clearPromptFailures", "rebuildLiveTracker", "sessionsChanged");
  return effects;
}

/** Record the accepted foreground completion: set the sticky bg-settle latch. */
export function applyForegroundSettled(s: SettleLatch, index: number): LifecycleEffect[] {
  s.bgSettledIndex = index;
  s.yielded = false;
  return ["endLiveTracker", "releaseNativePrompt", "sessionsChanged"];
}

/** Record a yielded / unknown-or-stale foreground outcome. */
export function applyYielded(s: SettleLatch, stale: boolean): LifecycleEffect[] {
  s.yielded = true;
  const effects: LifecycleEffect[] = ["streamEnd", "releaseNativePrompt", "sessionsChanged"];
  if (stale) effects.push("markStaleWorking", "parkQueue");
  return effects;
}

export function applyCancelled(s: SettleLatch): LifecycleEffect[] {
  s.cancelled = true;
  return ["releaseNativePrompt", "sessionsChanged"];
}

export function applyFailed(s: SettleLatch): LifecycleEffect[] {
  s.failed = true;
  return ["parkQueue", "sessionsChanged"];
}

export function applyDetached(s: SettleLatch): LifecycleEffect[] {
  s.pendingDetach = true;
  return ["sessionsChanged"];
}

export function applyCompaction(s: SettleLatch, active: boolean): LifecycleEffect[] {
  s.compaction = active;
  return ["sessionsChanged"];
}

/** Evidence required to decide whether the foreground may settle right now. */
export interface SettleEvidence extends ForegroundWork {
  now: number;
  quietMs: number;
  graceMs: number;
  hasCompletedReply: boolean;
  /** Last relevant reply step is strictly after the cursor floor and counts/branch align. */
  replyAligned: boolean;
  /** Streamed text matches the completed reply step. */
  streamMatchesReply: boolean;
  /** A background task started within the turn window is still running. */
  freshBackgroundTask: boolean;
  /** The native prompt reports idle for the candidate step. */
  nativeIdle: boolean;
  /** Hard force-after deadline (e.g. the 16-minute limit) bypasses the quiet window. */
  forceAfter?: number;
}

export type SettleDecision =
  | { allowed: true }
  | { allowed: false; reason: string };

const deny = (reason: string): SettleDecision => ({ allowed: false, reason });

/**
 * Pure foreground-settle gate. Encodes the four hard invariants at the decision
 * boundary: terminal/guard state and the per-cycle latch block; active foreground work
 * and unaligned/unmatched replies block; timing must be due. The bg/grace fast path
 * additionally needs stream agreement plus a live background task or native idle.
 */
export function evaluateForegroundSettle(s: SettleLatch, e: SettleEvidence): SettleDecision {
  if (s.cancelled) return deny("cancelled");
  if (s.failed) return deny("failed");
  if (s.pendingDetach) return deny("pending_detach");
  if (s.compaction) return deny("compaction");
  // The latch only protects the already-settled cycle; steerSent atomically clears it for
  // the next inputCount, so a stale latch can never block a new cycle.
  if (s.bgSettledIndex !== undefined) return deny("already_settled");

  const silence = e.now - s.foregroundAt;
  const quietDue = e.quietMs > 0 && silence >= e.quietMs;
  const graceDue = e.graceMs > 0 && silence >= e.graceMs && !!s.streamingText.trim();
  const latestEnded = s.latestPromptEndedAt !== undefined;
  const forced = e.forceAfter !== undefined;
  if (!latestEnded && !quietDue && !graceDue && !forced) return deny("not_due");

  // No premature idle: thought, pending thought or a running tool call keeps the turn
  // foreground-active even when a reply-shaped step exists.
  if (foregroundWorkActive(e)) return deny("foreground_work_active");
  if (!e.hasCompletedReply) return deny("no_completed_reply");
  // The transcript reply must belong to the current inputCount / branch / cursor floor.
  if (!e.replyAligned) return deny("reply_unaligned");

  // The grace fast path settles early on background work; it still needs the stream to
  // match and evidence that something real remains running (or native idle). The quiet
  // and latest-ended paths already waited long enough.
  if (!quietDue && !latestEnded && !forced) {
    if (!e.streamMatchesReply) return deny("stream_mismatch");
    if (!e.freshBackgroundTask && !e.nativeIdle) return deny("no_bg_or_native_idle");
  }
  return { allowed: true };
}

/** A queued entry the driver can advance. */
export interface QueueEntryLike {
  id: string;
  /** Options / runtime compatibility with the active turn (mode, channel, policy...). */
  compatible: boolean;
  /** A persisted dispatch marker means the entry cannot be sent again. */
  sendable: boolean;
}

export type QueueDriveDecision =
  | { op: "idle" }
  | { op: "wait" }
  | { op: "steer"; id: string }
  | { op: "dispatch"; id: string };

export interface QueueDriveContext {
  nativeOpen: boolean;
  finishPending: boolean;
  /** Explicit steer is permitted for the active turn (not compacting/cancelled...). */
  steerEnabled: boolean;
  procAlive: boolean;
}

function queueHead(queue: readonly QueueEntryLike[]): QueueEntryLike | undefined {
  return queue.find((entry) => entry.sendable);
}

/**
 * Pure queue-driving decision. Mirrors the runtime split between an in-turn steer
 * (`sendTurn` steer branch) and the released handoff / continuation (`PromptSession.next`
 * readiness). Invariant: a released foreground with a compatible sendable head can never
 * be told to wait indefinitely.
 */
export function decideQueueDrive(
  s: SettleLatch & { parkQueue?: boolean },
  queue: readonly QueueEntryLike[],
  ctx: QueueDriveContext,
): QueueDriveDecision {
  const head = queueHead(queue);
  if (!head) return { op: "idle" };
  if (s.parkQueue) return { op: "wait" };

  const released = isReleased(s);
  // An active (not yet released) open prompt accepts a compatible in-turn steer.
  if (!released && ctx.nativeOpen && ctx.steerEnabled && head.compatible) {
    return { op: "steer", id: head.id };
  }
  // PromptSession.next readiness: a pending finish is allowed once the turn is released
  // (or terminal / the worker is gone).
  const ready = !ctx.finishPending || released || s.cancelled || !ctx.procAlive;
  if (!ready) return { op: "wait" };
  if (ctx.nativeOpen && !head.compatible) return { op: "wait" };
  return { op: "dispatch", id: head.id };
}

/**
 * Send-now escape decision for the waiting/open-prompt tail of `sendNow`
 * (#32423). A sendable head exists and the runner is in the waiting gate
 * (`waiting && (!finishPending || released)`). When the open native prompt is
 * not handoff-eligible the old code threw `queuedPromptBusy` for the whole
 * cell, permanently trapping a compatible-ish head behind background work.
 * The correction is to cancel the held wait and let the unchanged FIFO pump
 * release the preserved head as a fresh turn. A busy refusal survives only when
 * cancellation is not safe (for example an owner approval/question pending).
 * This is the TypeScript twin of `turnfsm.DecideSendNow`.
 */
export type SendNowEscape =
  | { op: "no_head" }
  | { op: "wake" }
  | { op: "cancel_admit" }
  | { op: "fallthrough_cancel" }
  | { op: "busy"; reason: "cancel_unavailable" };

export interface SendNowEscapeInput {
  hasHead: boolean;
  waiting: boolean;
  finishPending: boolean;
  released: boolean;
  nativeOpen: boolean;
  handoffEligible: boolean;
  /** False only when the held wait cannot be cancelled safely. */
  cancelAvailable: boolean;
}

export function decideSendNowEscape(input: SendNowEscapeInput): SendNowEscape {
  if (!input.hasHead) return { op: "no_head" };
  const inWaitingGate = input.waiting && (!input.finishPending || input.released);
  if (!inWaitingGate) return { op: "fallthrough_cancel" };
  if (input.nativeOpen && !input.handoffEligible) {
    if (!input.cancelAvailable) return { op: "busy", reason: "cancel_unavailable" };
    return { op: "cancel_admit" };
  }
  return { op: "wake" };
}

/**
 * Full in-memory machine state used by the property harness. It extends the
 * production `SettleLatch` with normalized activity, transcript evidence and the
 * executor's residue ledger so traces can assert every hard invariant after each step.
 */
export interface TurnMachineState extends SettleLatch, ForegroundWork {
  quietMs: number;
  graceMs: number;
  hasCompletedReply: boolean;
  replyAligned: boolean;
  streamMatchesReply: boolean;
  freshBackgroundTask: boolean;
  nativeIdle: boolean;
  forceAfter?: number;
  /** Whether the executor currently holds a settledTurns entry + completion marker. */
  settledMemory: boolean;
  markerWritten: boolean;
  /** Incremented whenever the executor rebuilds the live tracker. */
  liveGeneration: number;
  /** inputCount for which a foreground settle was last applied. */
  settledInputCount?: number;
  /** Number of steer confirmations observed (cycle count). */
  steerCount: number;
}

export function createTurnMachineState(now = 0, inputCount = 1): TurnMachineState {
  return {
    inputCount,
    bgSettledIndex: undefined,
    lastBgReplyIndex: undefined,
    yielded: false,
    latestPromptEndedAt: undefined,
    foregroundAt: now,
    hardLimitAt: now,
    foregroundWorkAt: undefined,
    streamingText: "",
    cancelled: false,
    failed: false,
    pendingDetach: false,
    compaction: false,
    activeThought: false,
    pendingThought: false,
    runningToolCalls: 0,
    quietMs: 5_000,
    graceMs: 5_000,
    hasCompletedReply: false,
    replyAligned: false,
    streamMatchesReply: false,
    freshBackgroundTask: false,
    nativeIdle: false,
    settledMemory: false,
    markerWritten: false,
    liveGeneration: 0,
    settledInputCount: undefined,
    steerCount: 0,
  };
}

/** Build the settle evidence snapshot from the canonical state plus the logical clock. */
export function settleEvidence(s: TurnMachineState, now: number): SettleEvidence {
  return {
    now,
    quietMs: s.quietMs,
    graceMs: s.graceMs,
    activeThought: s.activeThought,
    pendingThought: s.pendingThought,
    runningToolCalls: s.runningToolCalls,
    hasCompletedReply: s.hasCompletedReply,
    replyAligned: s.replyAligned,
    streamMatchesReply: s.streamMatchesReply,
    freshBackgroundTask: s.freshBackgroundTask,
    nativeIdle: s.nativeIdle,
    forceAfter: s.forceAfter,
  };
}
