package turnfsm

import (
	"testing"
)

// TestSettleGate_MatchesProductionPredicate is the cross-language对照 test.
// Each row names the exact reject code selectForegroundCompletion /
// evaluateForegroundSettle emits in integrations/antigravity/src/turn-lifecycle.ts
// (and the turn-machine.ts cycle gate), and asserts the Go kernel returns the
// same decision. The first rows reproduce the REPORT §4.6 predicate witness.
func TestSettleGate_MatchesProductionPredicate(t *testing.T) {
	// A fully due, aligned, idle-evidenced settle that must be allowed.
	allowedEvidence := func() SettleEvidence {
		return SettleEvidence{
			now: 10_000, quietMs: 5_000, graceMs: 5_000,
			hasBase: true, hasCompletedReply: true, stepAligned: true,
			streamMatchesReply: true, nativeIdle: true,
		}
	}
	dueLatch := func() SettleLatch {
		return SettleLatch{foregroundAt: 0, hasLatestEnded: true, latestEndedAt: 1_000}
	}

	cases := []struct {
		name    string
		latch   SettleLatch
		ev      SettleEvidence
		want    SettleReason
		allowed bool
	}{
		{
			// REPORT §4.6 ACTUAL: stale bgSettledIndex survives the steer; the hard
			// selection gate rejects with unsettled_or_no_base.
			name: "stale_marker_after_steer_rejects_unsettled_or_no_base",
			latch: func() SettleLatch {
				l := dueLatch()
				l.hasSettledIndex = true
				l.settledIndex = 5
				return l
			}(),
			ev:   allowedEvidence(),
			want: SettleUnsettledOrNoBase,
		},
		{
			// REPORT §4.6 FIXED: steer atomically cleared the marker; the same
			// aligned transcript settles Turn 2.
			name:    "cleared_marker_aligned_settles",
			latch:   dueLatch(),
			ev:      allowedEvidence(),
			allowed: true,
			want:    SettleAllowed,
		},
		{
			name:  "no_base_rejects_unsettled_or_no_base",
			latch: dueLatch(),
			ev: func() SettleEvidence {
				e := allowedEvidence()
				e.hasBase = false
				return e
			}(),
			want: SettleUnsettledOrNoBase,
		},
		{
			name: "cancelled_rejects_unsettled_or_no_base_at_selection",
			latch: func() SettleLatch {
				l := dueLatch()
				l.cancelled = true
				return l
			}(),
			ev:   allowedEvidence(),
			want: SettleUnsettledOrNoBase,
		},
		{
			name: "not_due",
			latch: func() SettleLatch {
				l := SettleLatch{foregroundAt: 9_990, streamingText: "x"}
				return l // silence 10ms < quiet/grace, no latest-ended
			}(),
			ev: func() SettleEvidence {
				e := allowedEvidence()
				e.now = 10_000
				return e
			}(),
			want: SettleNotDue,
		},
		{
			name:  "no_completed_reply",
			latch: dueLatch(),
			ev: func() SettleEvidence {
				e := allowedEvidence()
				e.hasCompletedReply = false
				return e
			}(),
			want: SettleNoCompletedReply,
		},
		{
			name:  "foreground_work_active",
			latch: dueLatch(),
			ev: func() SettleEvidence {
				e := allowedEvidence()
				e.work = ForegroundWork{runningToolCalls: 1}
				e.lastCreatedMs = 5_000
				return e
			}(),
			want: SettleForegroundWork,
		},
		{
			name:  "step_unaligned",
			latch: dueLatch(),
			ev: func() SettleEvidence {
				e := allowedEvidence()
				e.stepAligned = false
				return e
			}(),
			want: SettleStepUnaligned,
		},
		{
			name: "grace_fast_path_stream_mismatch",
			latch: func() SettleLatch {
				// Not latest-ended; grace-due via silence + non-empty stream.
				return SettleLatch{foregroundAt: 0, streamingText: "partial"}
			}(),
			ev: func() SettleEvidence {
				e := allowedEvidence()
				e.now = 10_000     // silence 10s >= grace 5s ...
				e.quietMs = 30_000 // ... but below the long quiet window
				e.graceMs = 5_000
				e.streamMatchesReply = false
				return e
			}(),
			want: SettleStreamMismatch,
		},
		{
			name: "grace_fast_path_needs_bg_or_native_idle",
			latch: func() SettleLatch {
				return SettleLatch{foregroundAt: 0, streamingText: "partial"}
			}(),
			ev: func() SettleEvidence {
				e := allowedEvidence()
				e.now = 10_000
				e.quietMs = 30_000
				e.graceMs = 5_000
				e.streamMatchesReply = true
				e.freshBackgroundTask = false
				e.nativeIdle = false
				return e
			}(),
			want: SettleNoBGOrNativeIdle,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			d := SelectCompletion(tc.latch, tc.ev)
			if d.allowed != tc.allowed {
				t.Fatalf("allowed=%v want %v (reason %q)", d.allowed, tc.allowed, d.reason)
			}
			if d.reason != tc.want {
				t.Fatalf("reason=%q want %q", d.reason, tc.want)
			}
			// The cycle gate must independently name the latch/guard codes.
			if tc.latch.hasSettledIndex {
				if c := EvaluateCycle(tc.latch, tc.ev); c.reason != SettleAlreadySettled {
					t.Fatalf("cycle gate reason=%q want already_settled", c.reason)
				}
			}
		})
	}

	// The alignedStep conjunction is part of the same production-predicate
	//对照: it pins the exact cursor comparison used by the TS selector.
	t.Run("aligned_step_cursor", func(t *testing.T) {
		cursor := AlignedStep
		if !cursor(7, true, 5, 2, 2, "branch-a", "branch-a") {
			t.Fatal("step 7 > base 5, same branch and input count must align")
		}
		if cursor(5, true, 5, 2, 2, "b", "b") {
			t.Fatal("step equal to baseMax must not align")
		}
		if cursor(8, false, 5, 2, 2, "b", "b") {
			t.Fatal("non-integer step index must not align")
		}
		if cursor(8, true, 5, 2, 3, "b", "b") {
			t.Fatal("input count drift must not align")
		}
		if cursor(8, true, 5, 2, 2, "a", "b") {
			t.Fatal("branch drift must not align")
		}
	})
}

// TestSettleGate_TrimsStreamingTextBeforeEmpty mirrors the .trim() in
// turn-lifecycle.ts:201 (selectForegroundCompletion) and turn-machine.ts:242
// (evaluateForegroundSettle): a whitespace-only stream is empty for the grace
// fast path, so neither gate may treat it as a due stream.
func TestSettleGate_TrimsStreamingTextBeforeEmpty(t *testing.T) {
	// Silence 10s is past the 5s grace window but below the 30s quiet window,
	// with no latest-ended marker: only the grace stream path could make it due.
	ev := SettleEvidence{
		now: 10_000, quietMs: 30_000, graceMs: 5_000,
		hasBase: true, hasCompletedReply: true, stepAligned: true,
		streamMatchesReply: true, nativeIdle: true,
	}
	blank := SettleLatch{foregroundAt: 0, streamingText: " \n\t\r "}
	if d := SelectCompletion(blank, ev); d.Reason() != SettleNotDue {
		t.Fatalf("selector whitespace stream reason=%q, want not_due", d.Reason())
	}
	if d := EvaluateCycle(blank, ev); d.Reason() != SettleNotDue {
		t.Fatalf("cycle whitespace stream reason=%q, want not_due", d.Reason())
	}

	// Control: surrounding whitespace around real text is still a non-empty
	// trimmed stream, so the grace path opens and the decision moves past the
	// timing gate (here it reaches the stream/background evidence checks).
	real := SettleLatch{foregroundAt: 0, streamingText: "  partial  "}
	if d := SelectCompletion(real, ev); d.Reason() == SettleNotDue {
		t.Fatalf("trimmed real stream must open the grace path, got not_due")
	}
	if d := EvaluateCycle(real, ev); d.Reason() == SettleNotDue {
		t.Fatalf("cycle trimmed real stream must open the grace path, got not_due")
	}
}

// TestSettleGate_CycleNamesReplyUnaligned pins the one vocabulary split between
// the two TS gates: the selector rejects the cursor miss as step_unaligned
// (turn-lifecycle.ts:231), while the cycle gate rejects the same alignment miss
// as reply_unaligned (turn-machine.ts:252).
func TestSettleGate_CycleNamesReplyUnaligned(t *testing.T) {
	latch := SettleLatch{foregroundAt: 0, hasLatestEnded: true, latestEndedAt: 1_000}
	ev := SettleEvidence{
		now: 10_000, quietMs: 5_000, graceMs: 5_000,
		hasBase: true, hasCompletedReply: true, stepAligned: false,
	}
	if d := SelectCompletion(latch, ev); d.Reason() != SettleStepUnaligned {
		t.Fatalf("selector reason=%q, want step_unaligned", d.Reason())
	}
	if d := EvaluateCycle(latch, ev); d.Reason() != SettleReplyUnaligned {
		t.Fatalf("cycle reason=%q, want reply_unaligned", d.Reason())
	}
	if got := SettleReplyUnaligned.String(); got != "reply_unaligned" {
		t.Fatalf("SettleReplyUnaligned=%q, want reply_unaligned", got)
	}
}
