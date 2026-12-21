# Resident update handover ack and preflight-failure delivery

Cross-module pitfall in the resident-node hot handover: `nodecmd` drives it, `node.ResidentReload` drains and
announces, `devices.Machine.residentRestartBarrier` drains the manager side, and `rpc.Peer` tracks pending calls.
Tracked in #36326.

## The two drain counts are different sets

`ResidentReload.active` counts RPCs admitted by the **node** handlers. `rpc.Peer.pending` on the manager counts calls
the **manager** still waits for a reply to. They are not the same set, and on a co-located Hub + Manager + Node host
a call can be between the two across `node-attach.sock ↔ persona-link ↔ WebSocket ↔ Hub ↔ manager` and the Control/Bulk
lanes. `Prepare` may also reach its bounded handoff grace (60 s default) with short calls still active and force-pause
admission. So "`Prepare` paused and `active == 0`" does **not** mean the manager's `WaitPending` is already zero.

A hard-coded one-second `Announce` timeout therefore fired before the multi-hop drain finished. The bound is now
`residentHandoverAckTimeout` (30 s, matching the stdio-to-resident barrier budget); it is only an upper bound, so a
fast drain returns immediately and cancelling the worker context aborts at once.

## Closing the peer drops the report unless it is retained

`ResidentReload.exchange` closes the peer when the announcement context ends, and the old ordering called
`ReportUpdatePreflightFailure` only afterwards. The event then went to an empty/closed peer set and was lost. The
manager kept polling to its two-minute confirmation deadline and reported a misleading `version_mismatch` even though
the real cause was the ack timeout.

The terminal failure is now retained in one `nodekit.PreflightSlot` (a single pointer) and replayed to the next
peer that registers; a new drain clears the slot and a successful send clears it. The slot lives in
`internal/node/nodekit`, not the root `node` package: the root package is a strict no-net-growth size delta and the
flat micro-package count has a ceiling, so new reusable node helpers go into an existing owning kit. Do not "fix"
this by adding another retry state machine: one replay slot is the whole mechanism.

## Retry policy must respect the confirmation window

For an update id, a fast abandoned **closed connection** is cheap and gets one retry once a serving peer exists
(`residentHandoverUpdateAttempts = 2` total). An acknowledgement **deadline** is terminal on the first attempt: the
generous bound was already spent on a drain that did not finish, and repeating the grace plus ack would overrun the
manager's confirmation window. The terminal error is still reported and replayed, so the manager fails fast with the
real reason. Deployment and tailcat (`updateID == ""`) keep the older unbounded wait for a serving connection.

## Diagnose with the pending method names

When the barrier does not drain, log `rpc.Peer.PendingMethods()` (sorted) together with the reason; the node-side
`Announce` wraps the failing stage (`send node.restarting` vs `restart barrier state.load`). Without the method names
the timeout is indistinguishable from a stuck call.

## Tests that catch this

- `nodecmd.TestResidentRefusedHandoverRollsBackWithoutSIGKILL/announce-real-timeout-keeps-attach-alive` uses a real
  attach socket and asserts the retained failure reaches the reconnecting manager.
- `nodecmd.TestUpdateHandoverRetriesBoundedThenReportsFailure` and
  `TestUpdateHandoverDeadlineIsTerminalAndReportsImmediately` pin the retry/window policy.
- `nodekit.TestPreflightSlotReplaysToNextPeer` and `TestPreflightSlotSendDeliversAndClears` pin the replay slot and
  its clearing without a fixed sleep.
- `devices.TestResidentBarrierAbortClearsPauseAndReloadWindow` asserts the diagnostic names the stuck method.
