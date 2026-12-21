package turnfsm

import (
	"testing"

	"pgregory.net/rapid"
)

// TestCancelEscape_BusyStillCancelsAndAdmits_Rapid is property #6 (I4 /
// #32423). It pins the corrected sendNow escape matrix and the StopGate
// fail-closed matrix, then proves a cancel-and-admit decision preserves the FIFO
// head instead of dropping it or permanently rejecting it.
func TestCancelEscape_BusyStillCancelsAndAdmits_Rapid(t *testing.T) {
	// --- SendNow escape ---------------------------------------------------
	rapid.Check(t, func(rt *rapid.T) {
		in := SendNowInput{
			hasHead:         rapid.Bool().Draw(rt, "has-head"),
			waiting:         rapid.Bool().Draw(rt, "waiting"),
			finishPending:   rapid.Bool().Draw(rt, "finish-pending"),
			released:        rapid.Bool().Draw(rt, "released"),
			nativeOpen:      rapid.Bool().Draw(rt, "native-open"),
			handoffEligible: rapid.Bool().Draw(rt, "eligible"),
			cancelAvailable: rapid.Bool().Draw(rt, "cancel-available"),
		}
		d := DecideSendNow(in)

		// Closed vocabulary.
		switch d.action {
		case SendNowNoHead, SendNowWake,
			SendNowCancelAndAdmit, SendNowFallthroughCancel,
			SendNowRejectBusy:
		default:
			rt.Fatalf("unknown action %q", d.action)
		}

		waitingGate := in.waiting && (!in.finishPending || in.released)
		conflict := waitingGate && in.nativeOpen && !in.handoffEligible

		// Independent truth table for the decision.
		var want SendNowAction
		switch {
		case !in.hasHead:
			want = SendNowNoHead
		case conflict && !in.cancelAvailable:
			want = SendNowRejectBusy
		case conflict:
			want = SendNowCancelAndAdmit
		case waitingGate:
			want = SendNowWake
		default:
			want = SendNowFallthroughCancel
		}
		if d.action != want {
			rt.Fatalf("DecideSendNow(%+v)=%s want %s (%s)", in, d.action, want, d.reason)
		}

		// The #32423 core invariant: an open, non-handoff-eligible prompt in the
		// waiting gate is cancel-and-admit whenever cancellation is available.
		// The old code threw queuedPromptBusy for this whole cell.
		if in.hasHead && conflict && in.cancelAvailable && d.action != SendNowCancelAndAdmit {
			rt.Fatalf("escape violated: conflict with cancel available gave %s", d.action)
		}
		// RejectBusy is reachable ONLY when cancellation is unavailable.
		if d.action == SendNowRejectBusy && in.cancelAvailable {
			rt.Fatalf("busy rejection with cancellation available: %+v", in)
		}
		// Eligible steers must wake, never cancel (and only with a head).
		if in.hasHead && waitingGate && in.nativeOpen && in.handoffEligible && d.action != SendNowWake {
			rt.Fatalf("eligible steer became %s", d.action)
		}
	})

	// --- FIFO preservation across the cancel-and-admit escape -------------
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 8).Draw(rt, "queue-depth")
		q := NewDispatchQueue()
		for i := 0; i < n; i++ {
			id := string(rune('a'+i)) + "-msg"
			if _, r := q.Enqueue(id, "c-"+id); r != QueueOK {
				rt.Fatalf("enqueue %s: %q", id, r)
			}
		}
		head, ok := q.Head()
		if !ok {
			rt.Fatal("expected a head")
		}
		// The runtime decides cancel-and-admit for the non-handoff cell.
		d := DecideSendNow(SendNowInput{
			hasHead: true, waiting: true, finishPending: false,
			nativeOpen: true, handoffEligible: false, cancelAvailable: true,
		})
		if d.action != SendNowCancelAndAdmit {
			rt.Fatalf("expected cancel_and_admit, got %s", d.action)
		}
		// Cancellation of the held wait must NOT remove the preserved queue
		// head: the FIFO pump releases it as a fresh turn.
		stillHead, ok := q.Head()
		if !ok || stillHead.id != head.id {
			rt.Fatalf("head lost after cancel escape: before=%s after=%+v ok=%v", head.id, stillHead, ok)
		}
		got, r := q.DispatchHead()
		if r != QueueOK || got.id != head.id {
			rt.Fatalf("preserved head not dispatchable: got=%+v reason=%q want %s", got, r, head.id)
		}
		if q.Counts().queued != n-1 || q.Counts().inFlight != 1 {
			rt.Fatalf("ledger wrong after admit: %+v", q.Counts())
		}
	})

	// --- StopGate fail-closed matrix --------------------------------------
	rapid.Check(t, func(rt *rapid.T) {
		statuses := []StopStatus{
			StopStatusWorking, StopStatusBlocked,
			StopStatusDone, StopStatusIdle, StopStatusOther,
		}
		st := statuses[rapid.IntRange(0, len(statuses)-1).Draw(rt, "status")]
		e := StopEvidence{
			status:           st,
			approvalPending:  rapid.Bool().Draw(rt, "approval"),
			foregroundActive: rapid.Bool().Draw(rt, "fg-active"),
			backgroundHeld:   rapid.Bool().Draw(rt, "bg-held"),
		}
		d := DecideStopBackground(e)

		// Independent oracle.
		var wantAllow bool
		var wantReason StopReason
		switch {
		case e.approvalPending || st == StopStatusBlocked:
			wantAllow, wantReason = false, StopDenyApproval
		case st == StopStatusWorking:
			switch {
			case e.foregroundActive:
				wantAllow, wantReason = false, StopDenyTurn
			case e.backgroundHeld:
				wantAllow, wantReason = true, StopAllow
			default:
				wantAllow, wantReason = false, StopDenyTurn
			}
		default:
			wantAllow, wantReason = true, StopAllow
		}
		if d.allow != wantAllow || d.reason != wantReason {
			rt.Fatalf("DecideStopBackground(%+v)=%+v want allow=%v reason=%s", e, d, wantAllow, wantReason)
		}

		// Hard safety invariants.
		if e.approvalPending || st == StopStatusBlocked {
			if d.allow {
				rt.Fatalf("approval/blocked session allowed to stop background: %+v", e)
			}
		}
		if st == StopStatusWorking && e.foregroundActive && d.allow {
			rt.Fatalf("foreground-active Working allowed: %+v", e)
		}
		// The one new allow path.
		if st == StopStatusWorking && !e.foregroundActive && e.backgroundHeld && !e.approvalPending {
			if !d.allow || d.reason != StopAllow {
				rt.Fatalf("background-held Working not allowed: %+v %+v", e, d)
			}
		}
	})

	// Deterministic anchors for the exact #32423 node regression shape:
	// Working + BackgroundWaiting projection + no foreground step => allow.
	if d := DecideStopBackground(StopEvidence{
		status: StopStatusWorking, backgroundHeld: true,
	}); !d.allow {
		t.Fatalf("background-waiting Working must be allowed, got %+v", d)
	}
	// The pre-existing pinned shape: Working with background tasks but no
	// positive background-held projection and unknown foreground => deny.
	if d := DecideStopBackground(StopEvidence{
		status: StopStatusWorking,
	}); d.allow || d.reason != StopDenyTurn {
		t.Fatalf("ambiguous Working must fail closed, got %+v", d)
	}
}
