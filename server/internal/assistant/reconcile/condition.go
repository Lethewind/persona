package reconcile

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

type conditionStore interface {
	GetTodoCondition(context.Context, string) (*assistantwire.TodoConditionBinding, error)
	PutTodoCondition(context.Context, string, assistantwire.TodoCondition, time.Time) (*assistantwire.TodoConditionBinding, error)
	CommitTodoCondition(context.Context, assistantwire.TodoConditionBinding, assistantwire.TodoConditionBinding, *time.Time, *db.TodoReconcileProposal) error
}

type machineResources interface {
	MachineResources(string) (*proto.Machine, *proto.MetricSample, *bool)
}

func validateCondition(c assistantwire.TodoCondition) error {
	validText := func(s string, limit int) bool {
		return s != "" && len(s) <= limit && strings.TrimSpace(s) == s && !strings.ContainsFunc(s, unicode.IsControl)
	}
	if !c.Kind.Valid() || !validText(string(c.MachineID), 200) || !validText(c.Mount, 512) {
		return errors.New("machine_disk requires machine_id and an exact mount")
	}
	if !c.Comparison.Valid() {
		return errors.New("comparison must be lt, lte, gt or gte")
	}
	if (c.FreeBytes == nil) == (c.UsedPercent == nil) {
		return errors.New("exactly one of free_bytes and used_percent is required")
	}
	if c.FreeBytes != nil && *c.FreeBytes < 0 {
		return errors.New("free_bytes must be nonnegative")
	}
	if c.UsedPercent != nil && (math.IsNaN(*c.UsedPercent) || math.IsInf(*c.UsedPercent, 0) || *c.UsedPercent < 0 || *c.UsedPercent > 100) {
		return errors.New("used_percent must be between 0 and 100")
	}
	return nil
}

func compareCondition[T int64 | float64](value, threshold T, op assistantwire.TodoConditionComparison) bool {
	switch op {
	case assistantwire.TodoConditionComparisonLT:
		return value < threshold
	case assistantwire.TodoConditionComparisonLTE:
		return value <= threshold
	case assistantwire.TodoConditionComparisonGT:
		return value > threshold
	case assistantwire.TodoConditionComparisonGTE:
		return value >= threshold
	}
	return false
}

// Missing, ambiguous, future and older-than-three-samples metrics never prove that the premise cleared.
func evaluateCondition(c assistantwire.TodoCondition, sample *proto.MetricSample, now time.Time) (assistantwire.TodoConditionState, string) {
	if validateCondition(c) != nil || sample == nil {
		return assistantwire.TodoConditionStateInconclusive, ""
	}
	obs := sample.ObservedAt()
	age := now.Sub(obs)
	if obs.IsZero() || age < 0 || age > 30*time.Second {
		return assistantwire.TodoConditionStateInconclusive, ""
	}
	var disk *proto.DiskSpace
	for i := range sample.Disks {
		if sample.Disks[i].Mount == c.Mount {
			if disk != nil {
				return assistantwire.TodoConditionStateInconclusive, ""
			}
			disk = &sample.Disks[i]
		}
	}
	if disk == nil || disk.Total <= 0 || disk.Free < 0 || disk.Free > disk.Total {
		return assistantwire.TodoConditionStateInconclusive, ""
	}
	var active bool
	var summary string
	if c.FreeBytes != nil {
		active = compareCondition(disk.Free, *c.FreeBytes, c.Comparison)
		summary = fmt.Sprintf("%s %s: free_bytes=%d; premise free_bytes %s %d", c.MachineID, c.Mount, disk.Free, c.Comparison, *c.FreeBytes)
	} else {
		used := float64(disk.Total-disk.Free) / float64(disk.Total) * 100
		active = compareCondition(used, *c.UsedPercent, c.Comparison)
		summary = fmt.Sprintf("%s %s: used_percent=%.2f; premise used_percent %s %g", c.MachineID, c.Mount, used, c.Comparison, *c.UsedPercent)
	}
	if active {
		return assistantwire.TodoConditionStateActive, summary
	}
	return assistantwire.TodoConditionStateCleared, summary
}

func advanceCondition(before assistantwire.TodoConditionBinding, state assistantwire.TodoConditionState, sampleAt, now time.Time) (assistantwire.TodoConditionBinding, bool) {
	after := before
	after.CheckedAt = now.UTC()
	if state == assistantwire.TodoConditionStateInconclusive {
		after.State = state
		return after, false
	}
	if !sampleAt.After(before.SampleAt) {
		return after, false
	}
	after.SampleAt = sampleAt.UTC()
	after.State = state
	crossing := state == assistantwire.TodoConditionStateCleared && before.Armed
	if state == assistantwire.TodoConditionStateActive {
		after.Armed = true
		after.ProposalID = ""
	}
	if state == assistantwire.TodoConditionStateCleared {
		after.Armed = false
	}
	if crossing {
		after.Crossing++
	}
	return after, crossing
}

// EvaluateCondition writes only evidence. In particular it never calls apply, an owner decision writer or any close hook.
func (r *Reconciler) EvaluateCondition(ctx context.Context, todoID string) (*assistantwire.TodoConditionBinding, error) {
	if r == nil || r.store == nil {
		return nil, errors.New("condition evaluation unavailable")
	}
	st, ok := r.store.(conditionStore)
	if !ok {
		return nil, nil
	}
	for attempt := 0; attempt < 3; attempt++ {
		row, err := r.store.GetTodo(ctx, todoID)
		if err != nil {
			return nil, err
		}
		if row == nil || row.DoneAt != nil || row.Kind == db.KindConcern {
			return nil, db.ErrTodoNotFound
		}
		before, err := st.GetTodoCondition(ctx, todoID)
		if err != nil || before == nil {
			return before, err
		}
		var sample *proto.MetricSample
		if r.machines != nil {
			_, sample, _ = r.machines.MachineResources(string(before.Condition.MachineID))
		}
		now := r.now()
		state, summary := evaluateCondition(before.Condition, sample, now)
		var sampleAt time.Time
		if sample != nil {
			sampleAt = sample.ObservedAt().UTC()
		}
		if sampleAt.Before(row.CreatedAt) || row.ReopenedAt != nil && !sampleAt.After(*row.ReopenedAt) {
			state = assistantwire.TodoConditionStateInconclusive
		}
		previous := *before
		if row.ReopenedAt != nil && !previous.SampleAt.After(*row.ReopenedAt) {
			previous.Armed = false
			previous.ProposalID = ""
		}
		after, crossing := advanceCondition(previous, state, sampleAt, now)
		var proposal *db.TodoReconcileProposal
		if crossing {
			evidence := Evidence{Grade: GradeA, Kind: assistantwire.ReconcileEvidenceConditionCleared, Source: "machine_disk",
				ExternalRef: fmt.Sprintf("condition/%d/crossing/%d", before.Generation, after.Crossing), Summary: summary, ObservedAt: sampleAt}
			p := newProposal(*row, evidence, now)
			stored, err := proposalRow(p)
			if err != nil {
				return nil, err
			}
			proposal = &stored
			after.ProposalID = assistantwire.ReconcileProposalID(stored.ID)
		}
		if err := st.CommitTodoCondition(ctx, *before, after, row.ReopenedAt, proposal); errors.Is(err, db.ErrTodoConditionConflict) {
			continue
		} else if err != nil {
			return nil, err
		}
		after.Revision++
		return &after, nil
	}
	return nil, db.ErrTodoConditionConflict
}
