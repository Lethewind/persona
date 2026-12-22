package rolepipeline

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// ParallelHost owns the live task binding and the device calls. The pipeline
// owns the round, including recovery when there is no live producer.
type ParallelHost interface {
	DeliveryHost
	Logf(string, ...any)
	Producer(context.Context, *assistantwire.RolePipeline) (assistantwire.RolePipelineStageSession, bool)
	StartSeat(context.Context, *assistantwire.RolePipeline, assistantwire.RolePipelineStage, assistantwire.RolePipelineStageSession, string) (proto.Session, error)
	LinkSeat(context.Context, assistantwire.RolePipelineStageSession) error
	ReleaseProducers(context.Context)
	NextStage(context.Context, *assistantwire.RolePipeline, assistantwire.RolePipelineDecision, time.Time)
}

func updateRound(ctx context.Context, h ParallelHost, now time.Time, mutate func(*assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error)) (*assistantwire.RolePipeline, assistantwire.RolePipelineDecision, error) {
	return Update(
		func() (*assistantwire.RolePipeline, error) { return h.Load(ctx) },
		func(p *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
			return h.Save(ctx, p, expected, now)
		}, now, mutate)
}

// ReleaseResolvedSeats releases every read-only seat session once a parallel verification round has resolved.
func ReleaseResolvedSeats(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, stageIndex int, decision assistantwire.RolePipelineDecision) {
	if !ShouldReleaseSeats(p, stageIndex, decision) {
		return
	}
	ReleaseSeats(ctx, h, p.Stages[stageIndex].VerifySeats)
}

func ReleaseSeats(ctx context.Context, h DeliveryHost, seats []assistantwire.RolePipelineVerifySeat) {
	for _, seat := range seats {
		if seat.MachineID != "" && seat.SessionID != "" {
			h.Release(ctx, seat.MachineID, seat.SessionID)
		}
	}
}

// DispatchParallel starts independent read-only seats on the current producer's checkout.
func DispatchParallel(ctx context.Context, h ParallelHost, stageIndex int) {
	now := time.Now()
	p, err := h.Load(ctx)
	if err != nil || !ParallelStageActive(p, stageIndex) {
		return
	}
	todoID := p.TodoID
	head := LastProducedHead(p)
	if head == "" {
		failParallelSeats(ctx, h, stageIndex, "there is no upstream commit to verify")
		return
	}
	p, _, err = updateRound(ctx, h, now, func(p *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
		if !ParallelStageActive(p, stageIndex) {
			return assistantwire.RolePipelineDecision{}, false, nil
		}
		changed := LockParallelHead(p, stageIndex, head)
		if len(p.Stages[stageIndex].VerifySeats) == 0 {
			p.Stages[stageIndex].VerifySeats = InitialSeats(p.Stages[stageIndex].ParallelRoles)
			changed = true
		}
		return assistantwire.RolePipelineDecision{}, changed, nil
	})
	if err != nil || !ParallelStageActive(p, stageIndex) {
		return
	}
	stage := p.Stages[stageIndex]
	var pending []assistantwire.CollaborationRoleSlug
	for _, seat := range stage.VerifySeats {
		if seat.State == assistantwire.RolePipelineSeatStatePending && seat.SessionID == "" {
			pending = append(pending, seat.Role)
		}
	}
	if len(pending) == 0 {
		ScheduleSeatTimeout(ctx, h, stageIndex, p)
		return
	}
	ref, linked := h.Producer(ctx, p)
	if !linked {
		ref, _ = PriorStageSession(p)
	}
	if ref.MachineID == "" || ref.Cwd == "" {
		failParallelSeats(ctx, h, stageIndex, "no workspace is available for the verification seats")
		return
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	var finalP *assistantwire.RolePipeline
	var finalDec assistantwire.RolePipelineDecision
	for _, role := range pending {
		wg.Go(func() {
			seat := stage
			seat.Role, seat.ReadOnly, seat.Worktree = role, true, false
			session, err := h.StartSeat(ctx, p, seat, ref, head)
			result := SeatStartResult{Role: role, MachineID: ref.MachineID, SessionID: assistantwire.RolePipelineSessionID(session.SessionID)}
			if err != nil {
				result.Err = err.Error()
			}
			updated, dec, uerr := updateRound(ctx, h, time.Now(), func(p *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
				d, changed := ApplySeatStart(p, stageIndex, result, time.Now())
				return d, changed, nil
			})
			if uerr != nil {
				h.Logf("task %s: verification seat %s: %v", todoID, role, uerr)
			}
			if err == nil && result.SessionID != "" {
				// Persist and link this seat immediately so an early report finds its session supervised.
				live := false
				if uerr == nil && updated != nil {
					if seatRole, found := ActiveSeatForSession(updated, stageIndex, ref.MachineID, result.SessionID); found && seatRole == role {
						if lerr := h.LinkSeat(ctx, assistantwire.RolePipelineStageSession{MachineID: ref.MachineID, SessionID: result.SessionID, Cwd: ref.Cwd, Agent: session.Agent, ReadOnly: true}); lerr != nil {
							h.Logf("task %s: verification seat %s link: %v", todoID, role, lerr)
						} else {
							live = true
						}
					}
				}
				if live {
					// Cancellation may have landed between the save and the link: re-check and release if gone.
					if curP, lerr := h.Load(ctx); lerr != nil {
						live = false
					} else {
						_, live = ActiveSeatForSession(curP, stageIndex, ref.MachineID, result.SessionID)
					}
				}
				if !live {
					h.Release(ctx, ref.MachineID, result.SessionID)
				}
			}
			if uerr == nil && updated != nil && dec.State != "" && !dec.Waiting {
				mu.Lock()
				if finalP == nil {
					finalP, finalDec = updated, dec
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	reference := finalP
	if reference == nil {
		if latest, lerr := h.Load(ctx); lerr == nil {
			reference = latest
		}
	}
	// Clear superseded bindings too, without touching seats or replacements
	// that joined while the round was starting.
	if linked && reference != nil {
		h.ReleaseProducers(ctx)
	}
	if finalP != nil {
		finishParallelRound(ctx, h, finalP, stageIndex, finalDec, time.Now())
		return
	}
	if reference != nil {
		ScheduleSeatTimeout(ctx, h, stageIndex, reference)
	}
}

func ScheduleSeatTimeout(ctx context.Context, h ParallelHost, stageIndex int, p *assistantwire.RolePipeline) {
	if !h.On(ctx) {
		return
	}
	deadline, ok := NextSeatDeadline(p, stageIndex, SeatTimeout)
	if !ok {
		return
	}
	if time.Until(deadline) <= 0 {
		expireVerifySeats(ctx, h, stageIndex)
		return
	}
	time.AfterFunc(time.Until(deadline), func() { expireVerifySeats(context.Background(), h, stageIndex) })
}

func finishParallelRound(ctx context.Context, h ParallelHost, saved *assistantwire.RolePipeline, stageIndex int, decision assistantwire.RolePipelineDecision, now time.Time) {
	if decision.Waiting {
		ScheduleSeatTimeout(ctx, h, stageIndex, saved)
		return
	}
	ReleaseResolvedSeats(ctx, h, saved, stageIndex, decision)
	h.NextStage(ctx, saved, decision, now)
}

// expireVerifySeats degrades timed-out seats to failed so a stuck seat never blocks the pipeline forever.
func expireVerifySeats(ctx context.Context, h ParallelHost, stageIndex int) {
	if !h.On(ctx) {
		return
	}
	now := time.Now()
	saved, decision, err := updateRound(ctx, h, now, func(p *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
		if p.Current != stageIndex || (p.State != assistantwire.RolePipelineRunning && p.State != assistantwire.RolePipelineStateRework) {
			return assistantwire.RolePipelineDecision{}, false, nil
		}
		dec, changed := ExpireSeats(p, now, SeatTimeout)
		if !changed {
			return assistantwire.RolePipelineDecision{}, false, nil
		}
		return dec, true, nil
	})
	if err != nil || saved == nil {
		return
	}
	finishParallelRound(ctx, h, saved, stageIndex, decision, now)
}

// failParallelSeats fails every outstanding seat with reason (no upstream commit, no workspace) and settles.
func failParallelSeats(ctx context.Context, h ParallelHost, stageIndex int, reason string) {
	now := time.Now()
	saved, decision, err := updateRound(ctx, h, now, func(p *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
		if !ParallelStageActive(p, stageIndex) {
			return assistantwire.RolePipelineDecision{}, false, nil
		}
		changed := false
		for _, seat := range append([]assistantwire.RolePipelineVerifySeat(nil), p.Stages[stageIndex].VerifySeats...) {
			if SeatFailed(p, stageIndex, seat.Role, reason, now) {
				changed = true
			}
		}
		if !changed {
			return assistantwire.RolePipelineDecision{}, false, nil
		}
		if dec, resolved := SettleSeats(p, now); resolved {
			return dec, true, nil
		}
		return assistantwire.RolePipelineDecision{Accepted: true, Waiting: true, NextStage: p.Current, State: p.State}, true, nil
	})
	if err != nil || saved == nil {
		h.Logf("parallel verification stage %d: %v", stageIndex, err)
		return
	}
	finishParallelRound(ctx, h, saved, stageIndex, decision, now)
}
