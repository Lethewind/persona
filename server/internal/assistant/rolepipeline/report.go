package rolepipeline

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// reportReceipt builds the receipt an agent report feeds into the active stage.
func reportReceipt(p *assistantwire.RolePipeline, machine, session, kind, head, artifactRef, verdict, summary string, findings, evidence []string) (assistantwire.RolePipelineReceipt, error) {
	receiptKind := assistantwire.RoleReceiptDone
	if kind == upReportBlocked {
		receiptKind = assistantwire.RoleReceiptBlocked
	}
	in := assistantwire.RolePipelineReceipt{
		StageIndex: p.Current, Kind: receiptKind, Head: head, ArtifactRef: artifactRef, Verdict: verdict,
		Summary: summary, Findings: append(append([]string{}, findings...), evidence...),
	}
	var err error
	in.SeatRole, err = Reporter(p, machine, session)
	return in, err
}

const (
	upReportDone    = "done"
	upReportBlocked = "blocked"
)

// HandleReport feeds a report_to_supervisor receipt into an active pipeline and reports its outcome.
func HandleReport(ctx context.Context, h PersonalHost, machine, session, kind, head, artifactRef, verdict, summary string,
	findings, evidence []string, now time.Time) ReportOutcome {
	if !h.On(ctx) {
		return ReportOutcome{}
	}
	p, err := h.Load(ctx)
	if err != nil {
		return ReportOutcome{Note: "Collaboration pipeline: could not read its state: " + err.Error(), Handled: true, Refused: true}
	}
	if p == nil {
		return ReportOutcome{}
	}
	if p.State == assistantwire.RolePipelinePendingReview && kind == upReportDone && FinalPassed(p) {
		in, err := reportReceipt(p, machine, session, kind, head, artifactRef, verdict, summary, findings, evidence)
		if err == nil && matchesFinalReport(p, in) {
			// The receipt already committed. Only retry the guarded supervision write.
			decision := assistantwire.RolePipelineDecision{Accepted: true, WaitReview: true, State: p.State, NextStage: p.Current}
			return followUpReport(ctx, h, p, decision, in.SeatRole, now)
		}
		return ReportOutcome{}
	}
	if p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework {
		return ReportOutcome{}
	}
	if PersonalStage(p) {
		return ReportOutcome{Handled: true, Refused: true, Note: "This stage is assigned to a personal Agent."}
	}
	if kind != upReportDone && kind != upReportBlocked {
		return ReportOutcome{}
	}
	in, err := reportReceipt(p, machine, session, kind, head, artifactRef, verdict, summary, findings, evidence)
	if err != nil {
		return ReportOutcome{Note: err.Error(), Handled: true, Refused: true}
	}
	expected := ReportRevision(p, in)
	saved, decision, err := ApplyReceipt(
		func() (*assistantwire.RolePipeline, error) {
			cur, err := h.Load(ctx)
			if err != nil || cur == nil {
				return cur, err
			}
			if in.SeatRole != "" && !sameParallelSeat(p, cur, in.SeatRole) {
				return nil, ErrConflict
			}
			return cur, CheckTurn(cur, "")
		},
		func(p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
			return h.Save(ctx, p, expected, now)
		}, in, expected, now)
	if err != nil {
		return ReportOutcome{Note: "Collaboration pipeline: receipt not accepted: " + err.Error(), Handled: true, Refused: true}
	}
	if ShouldReleaseSeats(saved, in.StageIndex, decision) {
		for _, seat := range saved.Stages[in.StageIndex].VerifySeats {
			if seat.MachineID != "" && seat.SessionID != "" {
				h.ReleaseSeat(ctx, seat)
			}
		}
	}
	return followUpReport(ctx, h, saved, decision, in.SeatRole, now)
}

func matchesFinalReport(p *assistantwire.RolePipeline, in assistantwire.RolePipelineReceipt) bool {
	if p == nil || p.State != assistantwire.RolePipelinePendingReview || !FinalPassed(p) || len(p.Attempts) == 0 ||
		in.StageIndex != p.Current || in.Kind != assistantwire.RoleReceiptDone || p.Stages[p.Current].PersonalAgent != nil {
		return false
	}
	a := p.Attempts[len(p.Attempts)-1]
	role := p.Stages[p.Current].Role
	if len(p.Stages[p.Current].ParallelRoles) > 0 {
		role = a.Role
		in.Findings = append(slices.Clone(in.Findings), in.Evidence...)
		if in.SeatRole != "" && !strings.EqualFold(strings.TrimSpace(string(in.SeatRole)), string(role)) {
			return false
		}
	}
	return a.Accepted && a.Kind == in.Kind && a.StageIndex == in.StageIndex && a.Round == p.ReworkRounds+1 &&
		a.Role == role && a.Head == strings.ToLower(strings.TrimSpace(in.Head)) && a.ArtifactRef == strings.TrimSpace(in.ArtifactRef) &&
		a.Verdict == strings.TrimSpace(in.Verdict) && a.Summary == strings.TrimSpace(in.Summary) && slices.Equal(a.Findings, cleanRoleFindings(in.Findings))
}

func followUpReport(ctx context.Context, h PersonalHost, saved *assistantwire.RolePipeline, decision assistantwire.RolePipelineDecision, role assistantwire.CollaborationRoleSlug, now time.Time) ReportOutcome {
	if err := h.Advance(ctx, saved, decision, now); err != nil {
		h.Logf("task %s: follow up stage receipt: %v", saved.TodoID, err)
		note := "The receipt was recorded, but the next stage could not be dispatched."
		if decision.WaitReview {
			note = "The final receipt was recorded, but the supervisor's review could not be confirmed."
		}
		return ReportOutcome{Handled: true, FollowUpFailed: true, Note: note}
	}
	return OutcomeFor(decision, role)
}
