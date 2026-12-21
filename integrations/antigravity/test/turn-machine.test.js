import assert from "node:assert/strict";
import { test } from "node:test";
import {
  createTurnMachineState,
  steerSent,
  evaluateForegroundSettle,
  settleEvidence,
  applyForegroundSettled,
  decideQueueDrive,
  decideSendNowEscape,
  isReleased,
  BG_WAIT_GRACE_MS,
} from "../lib/turn-machine.js";

// Deterministic regression for the production #35511 interleaving:
//   background task pending -> Turn 1 5s bg settle -> Turn 2 steer injection
//   -> Turn 2 reply persisted + 5s quiet -> Turn 2 must settle and free the queue.
// Every clock value is an explicit logical timestamp; there are no timers.

function settleVerdict(m, now, extra = {}) {
  return evaluateForegroundSettle(m, { ...settleEvidence(m, now), ...extra });
}

test("online 4-step sequence: bg settle -> steer -> reply -> quiet settles Turn 2", () => {
  const m = createTurnMachineState(0, 1);
  // Turn 1 reply is complete and aligned, with a background task still running.
  m.streamingText = "Turn 1 answer.";
  m.hasCompletedReply = true;
  m.replyAligned = true;
  m.streamMatchesReply = true;
  m.freshBackgroundTask = true;
  m.latestPromptEndedAt = 1000;

  // 5s quiet window elapses: Turn 1 background-settles at step index 4.
  let now = 6000;
  assert.equal(settleVerdict(m, now).allowed, true);
  applyForegroundSettled(m, 4);
  assert.equal(m.bgSettledIndex, 4);
  assert.equal(isReleased(m), true);

  // Turn 2 is confirmed via runner.steer while the background task persists.
  const effects = steerSent(m, now);
  assert.equal(m.inputCount, 2);
  assert.equal(m.bgSettledIndex, undefined, "stale bgSettledIndex must be atomically cleared");
  assert.equal(m.yielded, false);
  assert.equal(m.latestPromptEndedAt, undefined);
  assert.equal(m.foregroundAt, now);
  assert.equal(m.lastBgReplyIndex, 4, "old settle floor is retained as cursor");
  for (const effect of ["clearSettledTurn", "clearCompletionMarker", "rebuildLiveTracker"]) {
    assert.ok(effects.includes(effect), `steer must emit ${effect}`);
  }

  // Turn 2 streams and its aligned completed reply lands.
  m.streamingText = "Turn 2 answer.";
  m.hasCompletedReply = true;
  m.replyAligned = true;
  m.streamMatchesReply = true;

  // Immediately after injection the silence clock restarted and the reply has not ended,
  // so it must not settle on Turn 1's age.
  assert.equal(settleVerdict(m, now).allowed, false, "Turn 2 cannot settle on Turn 1's age");

  m.latestPromptEndedAt = 12_000;

  // 5s of Turn 2 quiet elapse; the new cycle must settle despite the earlier latch.
  now = 17_000;
  const verdict = settleVerdict(m, now);
  assert.equal(verdict.allowed, true, verdict.allowed ? "" : verdict.reason);
  applyForegroundSettled(m, 7);
  assert.equal(m.bgSettledIndex, 7);
  assert.equal(m.inputCount, 2);
});

test("steer reset is atomic even when Turn 1 was yielded rather than bg-settled", () => {
  const m = createTurnMachineState(0, 1);
  m.yielded = true;
  m.latestPromptEndedAt = 500;
  m.foregroundAt = 0;
  const effects = steerSent(m, 900);
  assert.equal(m.yielded, false);
  assert.equal(m.bgSettledIndex, undefined);
  assert.equal(m.latestPromptEndedAt, undefined);
  assert.equal(m.inputCount, 2);
  assert.ok(effects.includes("clearSettledTurn"));
});

test("a running thought or tool blocks settle even with a completed reply", () => {
  const m = createTurnMachineState(0, 1);
  m.streamingText = "answer";
  m.hasCompletedReply = true;
  m.replyAligned = true;
  m.latestPromptEndedAt = 0;
  m.foregroundAt = 0;
  assert.equal(settleVerdict(m, BG_WAIT_GRACE_MS).allowed, true);

  m.activeThought = true;
  assert.equal(settleVerdict(m, BG_WAIT_GRACE_MS).allowed, false);
  m.activeThought = false;
  m.runningToolCalls = 1;
  assert.equal(settleVerdict(m, BG_WAIT_GRACE_MS).allowed, false);
});

test("unaligned or mismatched replies never settle", () => {
  const m = createTurnMachineState(0, 1);
  m.quietMs = 600_000; // keep the quiet window closed so the grace fast path is exercised
  m.streamingText = "answer";
  m.hasCompletedReply = true;
  m.latestPromptEndedAt = 0;
  m.foregroundAt = 0;

  m.replyAligned = false;
  assert.equal(settleVerdict(m, BG_WAIT_GRACE_MS).allowed, false);
  m.replyAligned = true;
  m.streamMatchesReply = false;
  // Force the grace fast path (no latest-ended / quiet) which requires stream agreement.
  m.latestPromptEndedAt = undefined;
  m.freshBackgroundTask = true;
  assert.equal(settleVerdict(m, BG_WAIT_GRACE_MS).allowed, false);

  // With stream agreement and a live background task the grace path allows it.
  m.streamMatchesReply = true;
  assert.equal(settleVerdict(m, BG_WAIT_GRACE_MS).allowed, true);
});

test("terminal guards block settle", () => {
  for (const mutate of [(m) => (m.cancelled = true), (m) => (m.failed = true), (m) => (m.pendingDetach = true), (m) => (m.compaction = {})]) {
    const m = createTurnMachineState(0, 1);
    m.hasCompletedReply = true;
    m.replyAligned = true;
    m.latestPromptEndedAt = 0;
    mutate(m);
    assert.equal(settleVerdict(m, 100).allowed, false);
  }
});

test("queue driver advances a compatible head once the foreground is released", () => {
  const m = createTurnMachineState(0, 1);
  m.bgSettledIndex = 4;
  const queue = [{ id: "q1", compatible: true, sendable: true }];
  const ctx = { nativeOpen: true, finishPending: false, steerEnabled: true, procAlive: true };
  const decision = decideQueueDrive(m, queue, ctx);
  assert.ok(decision.op === "dispatch" || decision.op === "steer", `expected advance, got ${decision.op}`);
});

test("queue driver steers an active open prompt when not released", () => {
  const m = createTurnMachineState(0, 1);
  const queue = [{ id: "q1", compatible: true, sendable: true }];
  const decision = decideQueueDrive(m, queue, { nativeOpen: true, finishPending: false, steerEnabled: true, procAlive: true });
  assert.equal(decision.op, "steer");
  assert.equal(decision.id, "q1");
});

test("queue driver waits on an incompatible head rather than skipping it", () => {
  const m = createTurnMachineState(0, 1);
  m.bgSettledIndex = 4;
  const queue = [{ id: "q1", compatible: false, sendable: true }];
  const decision = decideQueueDrive(m, queue, { nativeOpen: true, finishPending: false, steerEnabled: true, procAlive: true });
  assert.equal(decision.op, "wait");
});

// #32423: Send Now behind a held background prompt. The old implementation threw
// queuedPromptBusy() for every open, non-handoffable prompt. The escape instead
// cancels a safely cancellable hold and lets the FIFO pump admit the preserved
// head; busy survives only while an owner question/approval makes cancel unsafe.
test("send-now escape matrix matches the safe-cancel policy", () => {
  const base = {
    hasHead: true,
    waiting: true,
    finishPending: false,
    released: true,
    nativeOpen: true,
    handoffEligible: false,
    cancelAvailable: true,
  };
  const cases = [
    // No head: nothing to escape to.
    [{ hasHead: false }, { op: "no_head" }],
    // Outside the released waiting gate: fall through to the generic cancel path.
    [{ waiting: false }, { op: "fallthrough_cancel" }],
    [{ finishPending: true, released: false }, { op: "fallthrough_cancel" }],
    // A deferred finish is safe to interrupt only once the turn is released.
    [{ finishPending: true, released: true }, { op: "cancel_admit" }],
    // Open native prompt that cannot hand off: cancel and admit when safe.
    [{}, { op: "cancel_admit" }],
    // A pending permission/question makes cancellation unsafe: stay busy.
    [{ cancelAvailable: false }, { op: "busy", reason: "cancel_unavailable" }],
    // The prompt is not open, or the head can hand off directly: wake the wait.
    [{ nativeOpen: false }, { op: "wake" }],
    [{ handoffEligible: true }, { op: "wake" }],
    [{ nativeOpen: false, handoffEligible: false }, { op: "wake" }],
  ];
  for (const [patch, expected] of cases) {
    const decision = decideSendNowEscape({ ...base, ...patch });
    assert.deepEqual(decision, expected, JSON.stringify(patch));
  }
});

test("send-now escape never cancels while an approval is outstanding", () => {
  const decision = decideSendNowEscape({
    hasHead: true,
    waiting: true,
    finishPending: false,
    released: true,
    nativeOpen: true,
    handoffEligible: false,
    cancelAvailable: false,
  });
  assert.equal(decision.op, "busy");
  assert.equal(decision.reason, "cancel_unavailable");
});
