package rolepipeline

import (
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// copyCached is Clone for a document that Clone returned, as every document in a Book is. Another trip through JSON
// would not change such a document, so its fields are copied directly. Any other document needs Clone, which also
// normalizes empty lists, times and invalid text.
func copyCached(p *assistantwire.RolePipeline) *assistantwire.RolePipeline {
	if p == nil {
		return nil
	}
	out := *p
	out.Delivery = copyPtr(p.Delivery)
	if out.Delivery != nil {
		out.Delivery.StartFrom = copyPtr(out.Delivery.StartFrom)
	}
	out.PersonalTurn = copyPtr(p.PersonalTurn)
	out.Stages = copyEach(p.Stages, func(st *assistantwire.RolePipelineStage) {
		st.PersonalAgent = copyPtr(st.PersonalAgent)
		st.ParallelRoles = slices.Clone(st.ParallelRoles)
		st.VerifySeats = copySeats(st.VerifySeats)
	})
	out.Attempts = copyEach(p.Attempts, func(a *assistantwire.RolePipelineAttempt) {
		a.Findings = slices.Clone(a.Findings)
	})
	out.Reworks = copyEach(p.Reworks, func(rw *assistantwire.RolePipelineRework) {
		rw.Findings = slices.Clone(rw.Findings)
		rw.Checks = copyEach(rw.Checks, func(c *assistantwire.ReviewCheck) {
			c.Artifacts = slices.Clone(c.Artifacts)
			c.Index = copyPtr(c.Index)
		})
	})
	out.HotSwaps = slices.Clone(p.HotSwaps)
	out.HotSwapReceipts = maps.Clone(p.HotSwapReceipts)
	out.StageHeads = slices.Clone(p.StageHeads)
	out.StageSessions = slices.Clone(p.StageSessions)
	out.ReceiptNudge = copyPtr(p.ReceiptNudge)
	out.RecoveryOps = copyEach(p.RecoveryOps, func(op *assistantwire.RolePipelineRecoveryOp) {
		op.DeliveryTarget = copyPtr(op.DeliveryTarget)
		op.RetiredSeats = copySeats(op.RetiredSeats)
	})
	out.RecoveryReceipts = maps.Clone(p.RecoveryReceipts)
	out.CancelReceipts = maps.Clone(p.CancelReceipts)
	out.RetiredSeats = copySeats(p.RetiredSeats)
	return &out
}

func copySeats(seats []assistantwire.RolePipelineVerifySeat) []assistantwire.RolePipelineVerifySeat {
	return copyEach(seats, func(s *assistantwire.RolePipelineVerifySeat) { s.Findings = slices.Clone(s.Findings) })
}

func copyPtr[T any](p *T) *T {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

// copyEach copies in and lets own replace what each copied element still shares with its original.
func copyEach[T any](in []T, own func(*T)) []T {
	out := slices.Clone(in)
	for i := range out {
		own(&out[i])
	}
	return out
}
