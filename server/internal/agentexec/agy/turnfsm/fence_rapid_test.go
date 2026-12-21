package turnfsm

import (
	"testing"
	"time"

	"pgregory.net/rapid"
)

// TestAgyTurnEvidence_FenceIdempotent is property/contrast #8. It pins the
// pure extraction of the NativeTurnVerified fence in server/internal/node/agyturn.go
// (the conjunction at applyAgyTurnEvidence and the Working/Done verdict) and
// proves the decision is idempotent: the same evidence always yields the same
// answer across repeated evaluations, as a projection must.
func TestAgyTurnEvidence_FenceIdempotent(t *testing.T) {
	base := time.Unix(1_700_000_000, 0).UTC()

	// A fence that satisfies every production clause (agyturn.go:63-65).
	validFence := func() EvidenceFence {
		return EvidenceFence{
			conversation:       "conv-1",
			reportConversation: "conv-1",
			inputDigest:        "digest-1",
			reportDigest:       "digest-1",
			inputSeq:           3,
			inputAt:            base,
			reportAt:           base.Add(2 * time.Second),
			invocationSteps:    5,
			lastSeq:            9,
		}
	}

	// Each production clause, when violated, must reject the fence.
	t.Run("clause_violations_reject", func(t *testing.T) {
		cases := map[string]func(EvidenceFence) EvidenceFence{
			"conversation_mismatch": func(f EvidenceFence) EvidenceFence {
				f.reportConversation = "other"
				return f
			},
			"empty_input_digest": func(f EvidenceFence) EvidenceFence {
				f.inputDigest = ""
				return f
			},
			"digest_mismatch": func(f EvidenceFence) EvidenceFence {
				f.reportDigest = "different"
				return f
			},
			"zero_input_seq": func(f EvidenceFence) EvidenceFence {
				f.inputSeq = 0
				return f
			},
			"zero_input_at": func(f EvidenceFence) EvidenceFence {
				f.inputAt = time.Time{}
				return f
			},
			"input_after_report": func(f EvidenceFence) EvidenceFence {
				f.inputAt = f.reportAt.Add(time.Second)
				return f
			},
			"invocation_before_input": func(f EvidenceFence) EvidenceFence {
				f.invocationSteps = f.inputSeq - 1
				return f
			},
			"invocation_after_last_seq": func(f EvidenceFence) EvidenceFence {
				f.invocationSteps = f.lastSeq + 1
				return f
			},
		}
		for name, mutate := range cases {
			t.Run(name, func(t *testing.T) {
				if mutate(validFence()).Accepts() {
					t.Fatalf("clause violation %s must reject the fence", name)
				}
			})
		}
		if !validFence().Accepts() {
			t.Fatal("the baseline fence must accept")
		}
	})

	// Contrast rows mirror the Working/Done verdict expressions in
	// agyturn.go:68-74 exactly.
	t.Run("verdict_parity", func(t *testing.T) {
		workingOK := NativeVerdictInput{
			fence: validFence(), status: NativeStatusWorking,
			event: NativeEventPreInvocation, finalSeq: 4, cancelledSeq: 2,
		}
		if !NativeTurnVerified(workingOK) {
			t.Fatal("Working PreInvocation within invocation ceiling must verify")
		}
		doneOK := NativeVerdictInput{
			fence: validFence(), status: NativeStatusDone,
			event: NativeEventStop, reportSettled: true,
			finalSeq: 7, replyAt: base.Add(time.Second),
		}
		if !NativeTurnVerified(doneOK) {
			t.Fatal("Done Stop settled with final past invocation and reply before report must verify")
		}

		bad := []struct {
			name string
			in   NativeVerdictInput
		}{
			{"working_wrong_event", func() NativeVerdictInput {
				in := workingOK
				in.event = NativeEventStop
				return in
			}()},
			{"working_final_beyond_ceiling", func() NativeVerdictInput {
				in := workingOK
				in.finalSeq = 6
				return in
			}()},
			{"working_cancelled_beyond_ceiling", func() NativeVerdictInput {
				in := workingOK
				in.cancelledSeq = 6
				return in
			}()},
			{"done_wrong_event", func() NativeVerdictInput {
				in := doneOK
				in.event = NativeEventPreInvocation
				return in
			}()},
			{"done_not_settled", func() NativeVerdictInput {
				in := doneOK
				in.reportSettled = false
				return in
			}()},
			{"done_final_not_past_invocation", func() NativeVerdictInput {
				in := doneOK
				in.finalSeq = 5
				return in
			}()},
			{"done_reply_zero", func() NativeVerdictInput {
				in := doneOK
				in.replyAt = time.Time{}
				return in
			}()},
			{"done_reply_after_report", func() NativeVerdictInput {
				in := doneOK
				in.replyAt = in.fence.reportAt.Add(time.Second)
				return in
			}()},
			{"unknown_status", func() NativeVerdictInput {
				in := doneOK
				in.status = "blocked"
				return in
			}()},
		}
		for _, tc := range bad {
			t.Run(tc.name, func(t *testing.T) {
				if NativeTurnVerified(tc.in) {
					t.Fatalf("%s must not verify", tc.name)
				}
			})
		}
	})

	// Rapid idempotency: random evidence, repeated evaluation is stable and a
	// rejected fence never verifies.
	rapid.Check(t, func(rt *rapid.T) {
		f := EvidenceFence{
			conversation:       rapid.StringMatching(`c[0-9]`).Draw(rt, "conv"),
			reportConversation: rapid.StringMatching(`c[0-9]`).Draw(rt, "report-conv"),
			inputDigest:        rapid.StringMatching(`d[0-9]`).Draw(rt, "in-digest"),
			reportDigest:       rapid.StringMatching(`d[0-9]`).Draw(rt, "report-digest"),
			inputSeq:           rapid.IntRange(0, 10).Draw(rt, "input-seq"),
			invocationSteps:    rapid.IntRange(0, 12).Draw(rt, "invocation"),
			lastSeq:            rapid.IntRange(0, 15).Draw(rt, "last-seq"),
		}
		offset := rapid.IntRange(-3, 3).Draw(rt, "time-offset")
		f.inputAt = base
		f.reportAt = base.Add(time.Duration(offset) * time.Second)
		if rapid.Bool().Draw(rt, "zero-input-at") {
			f.inputAt = time.Time{}
		}

		in := NativeVerdictInput{
			fence:         f,
			status:        []string{NativeStatusWorking, NativeStatusDone}[rapid.IntRange(0, 1).Draw(rt, "status")],
			event:         []string{NativeEventPreInvocation, NativeEventStop}[rapid.IntRange(0, 1).Draw(rt, "event")],
			reportSettled: rapid.Bool().Draw(rt, "settled"),
			finalSeq:      rapid.IntRange(0, 15).Draw(rt, "final"),
			cancelledSeq:  rapid.IntRange(0, 15).Draw(rt, "cancelled"),
			replyAt:       base.Add(time.Duration(rapid.IntRange(-2, 4).Draw(rt, "reply-offset")) * time.Second),
		}

		first := NativeTurnVerified(in)
		for i := 0; i < 5; i++ {
			if got := NativeTurnVerified(in); got != first {
				rt.Fatalf("verdict not idempotent at repeat %d: first=%v got=%v", i, first, got)
			}
		}
		if first && !f.Accepts() {
			rt.Fatal("a true verdict requires an accepted fence")
		}
	})
}
