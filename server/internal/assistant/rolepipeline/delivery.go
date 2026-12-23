package rolepipeline

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// DeliveryHost is the manager of one task. Only the manager can change task membership.
type DeliveryHost interface {
	personalStageReader
	Save(context.Context, *assistantwire.RolePipeline, int64, time.Time) (*assistantwire.RolePipeline, error)
	Call(context.Context, string, string, any, any) error
	Link(context.Context, assistantwire.RolePipelineStageSession) error
	Release(context.Context, assistantwire.RolePipelineMachineID, assistantwire.RolePipelineSessionID)
}

// StillClaimed checks cancellation again after slow workspace preparation.
func StillClaimed(ctx context.Context, h DeliveryHost, op *assistantwire.RoleStageDelivery) bool {
	p, err := h.Load(ctx)
	if err != nil || !h.On(ctx) || p == nil || p.Delivery == nil || p.Delivery.Key != op.Key {
		return false
	}
	if settled(p) {
		p.Delivery = nil
		_, _ = h.Save(ctx, p, p.Revision, time.Now())
		return false
	}
	return delivering(p) && p.Current == op.Target.StageIndex
}

func settled(p *assistantwire.RolePipeline) bool {
	return p.State == assistantwire.RolePipelineCancelled || p.State == assistantwire.RolePipelineCompleted
}

func delivering(p *assistantwire.RolePipeline) bool {
	return p != nil && p.Current >= 0 && p.Current < len(p.Stages) && (p.State == assistantwire.RolePipelineRunning || p.State == assistantwire.RolePipelineStateRework)
}

// ClaimDelivery fences concurrent dispatchers before the node sees any work.
func ClaimDelivery(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, target assistantwire.RolePipelineStageSession, previous assistantwire.RolePipelineSessionID, now time.Time) (*assistantwire.RolePipeline, error) {
	if !h.On(ctx) || !delivering(p) || p.Current != target.StageIndex || p.Delivery != nil {
		return nil, ErrConflict
	}
	next := Clone(p)
	target.At = now
	next.Delivery = &assistantwire.RoleStageDelivery{Key: proto.NewStartIdempotencyKey(now), PriorState: p.State, Target: target, Previous: previous}
	return h.Save(ctx, next, p.Revision, now)
}

// PrepareDelivery attaches a durable handoff claim to next before it is saved, so the rework state and the locked
// routing intent commit with the same compare-and-set write. It does not touch the store.
func PrepareDelivery(next *assistantwire.RolePipeline, target assistantwire.RolePipelineStageSession, previous assistantwire.RolePipelineSessionID, now time.Time) error {
	if !delivering(next) || next.Current != target.StageIndex || next.Delivery != nil {
		return ErrConflict
	}
	target.At = now
	next.Delivery = &assistantwire.RoleStageDelivery{Key: proto.NewStartIdempotencyKey(now), PriorState: next.State, Target: target, Previous: previous}
	return nil
}

// FinishDelivery commits only the operation that still owns the stage. An unknown
// outcome stays claimed until the node confirms it. Never replay a write here.
func FinishDelivery(ctx context.Context, h DeliveryHost, op *assistantwire.RoleStageDelivery, session assistantwire.RolePipelineSessionID, agent string, refusal error, now time.Time) error {
	p, err := h.Load(ctx)
	if err != nil {
		return err
	}
	if !h.On(ctx) || p == nil || p.Delivery == nil || p.Delivery.Key != op.Key || p.Current != op.Target.StageIndex {
		return ErrConflict
	}
	target := op.Target
	p.Delivery = nil
	if settled(p) {
		if target.SessionID == "" && session != "" && session != op.Previous {
			h.Release(ctx, target.MachineID, session)
		}
		if _, err := h.Save(ctx, p, p.Revision, now); err != nil {
			return err
		}
		return ErrConflict
	}
	if p.State == assistantwire.RolePipelineNeedsUser {
		p.State = op.PriorState
	}
	if !delivering(p) {
		return ErrConflict
	}
	if refusal != nil {
		_, err = Decide(p, assistantwire.RolePipelineReceipt{StageIndex: p.Current, Kind: assistantwire.RoleReceiptBlocked, Summary: refusal.Error()}, now)
		if err != nil {
			return err
		}
		_, err = h.Save(ctx, p, p.Revision, now)
		return err
	}
	if target.SessionID == "" {
		if session == "" || session == op.Previous {
			return ErrConflict
		}
		target.SessionID = session
		if agent != "" {
			target.Agent = agent
		}
		if err = h.Link(ctx, target); err != nil {
			return err
		}
	}
	BindStageSession(p, target, now)
	if n := len(p.HotSwaps); n > 0 {
		swap := &p.HotSwaps[n-1]
		if swap.StageIndex == p.Current && swap.ToRole == p.Stages[p.Current].Role {
			swap.HandoffSent = true
		}
	}
	if _, err = h.Save(ctx, p, p.Revision, now); err != nil {
		// Cancellation can be followed by a replacement while Link is in flight.
		if cur, e := h.Load(ctx); e == nil && cur != nil && (settled(cur) || !cur.CreatedAt.Equal(p.CreatedAt)) &&
			op.Target.SessionID == "" && !StageBoundToAgent(cur, target.MachineID, target.SessionID) {
			h.Release(ctx, target.MachineID, target.SessionID)
		}
		return err
	}
	if op.Previous != "" && op.Previous != target.SessionID {
		h.Release(ctx, target.MachineID, op.Previous)
	}
	return nil
}

// RecoveryHost checks the receipt of a keyed start before adopting it.
type RecoveryHost interface {
	DeliveryHost
	CheckRecovered(context.Context, assistantwire.RolePipelineStageSession) error
}

// ReconcileDelivery uses read-only receipts on restart and after a lost reply.
// A missing receipt alone cannot establish that the write never ran.
func ReconcileDelivery(ctx context.Context, h RecoveryHost, p *assistantwire.RolePipeline, now time.Time) error {
	if !h.On(ctx) || p == nil || p.Delivery == nil {
		return nil
	}
	op := p.Delivery
	target := op.Target
	if delivering(p) && now.Sub(target.At) > 5*time.Minute {
		waiting := Clone(p)
		waiting.State = assistantwire.RolePipelineNeedsUser
		if _, err := h.Save(ctx, waiting, p.Revision, now); err != nil {
			return err
		}
	}
	read, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if target.SessionID != "" {
		var echo proto.SessionEchoStatus
		err := h.Call(read, string(target.MachineID), proto.MethodSessionEchoStatus, proto.SessionEchoParams{SessionID: wireids.SessionID(target.SessionID), ClientMsgID: wireids.ClientMsgID(op.Key)}, &echo)
		if err != nil {
			return err
		}
		if echo.State == proto.EchoSeen {
			return FinishDelivery(ctx, h, op, target.SessionID, "", nil, now)
		}
		if echo.State != proto.EchoKnownUnseen || now.Sub(target.At) < time.Minute {
			return nil
		}
	} else {
		var status proto.StartStatus
		err := h.Call(read, string(target.MachineID), proto.MethodStartStatus, proto.StartStatusParams{IdempotencyKey: op.Key}, &status)
		if err != nil {
			return err
		}
		if status.State == proto.StartStatusStarted && status.SessionID != "" {
			target.SessionID = assistantwire.RolePipelineSessionID(status.SessionID)
			if target.SessionID == op.Previous {
				return ErrConflict
			}
			return FinishDelivery(ctx, h, op, target.SessionID, "", h.CheckRecovered(ctx, target), now)
		}
		if status.State != proto.StartStatusUnknown || !status.RetrySafe || now.Sub(target.At) < 5*time.Minute {
			return nil
		}
	}
	return FinishDelivery(ctx, h, op, "", "", errors.New("the computer did not receive the stage handoff"), now)
}

// SendStage uses the same operation key for sending and later echo lookup.
func SendStage(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, target assistantwire.RolePipelineStageSession, text string, unknown func(error) bool) error {
	claimed, err := ClaimDelivery(ctx, h, p, target, "", time.Now())
	if err != nil {
		return err
	}
	return SendClaimedStage(ctx, h, claimed.Delivery, text, unknown)
}

// SendClaimedStage sends the stage message for a delivery claim already persisted with the document. A definite
// refusal finishes the claim as a blocked receipt; an unknown outcome leaves the claim for ReconcileDelivery.
func SendClaimedStage(ctx context.Context, h DeliveryHost, op *assistantwire.RoleStageDelivery, text string, unknown func(error) bool) error {
	if op == nil {
		return ErrConflict
	}
	target := op.Target
	send, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	var reply struct {
		OK     bool `json:"ok"`
		Queued bool `json:"queued"`
		Waits  bool `json:"waits_on_computer"`
	}
	err := h.Call(send, string(target.MachineID), assistantwire.DeviceSessionSend, map[string]any{"session_id": string(target.SessionID), "client_msg_id": string(op.Key), "text": text}, &reply)
	if err != nil && (unknown(err) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled)) {
		return err
	}
	if err == nil && (reply.Queued || reply.Waits) {
		return nil
	}
	if err == nil && !reply.OK {
		err = errors.New("the computer did not accept the stage handoff")
	}
	finishErr := FinishDelivery(context.WithoutCancel(ctx), h, op, target.SessionID, "", err, time.Now())
	return errors.Join(err, finishErr)
}

// Outstanding snapshots only unresolved deliveries while the manager holds its cache lock.
func Outstanding(byTodo map[string]*assistantwire.RolePipeline) map[string]*assistantwire.RolePipeline {
	var out map[string]*assistantwire.RolePipeline
	for id, p := range byTodo {
		if p != nil && p.Delivery != nil {
			if out == nil {
				out = map[string]*assistantwire.RolePipeline{}
			}
			out[id] = Clone(p)
		}
	}
	return out
}

// PrepareWorkspace runs after the claim so concurrent dispatch cannot create two worktrees.
func PrepareWorkspace(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, prev assistantwire.RolePipelineStageSession, create func() (string, error)) (string, error) {
	var cwd string
	writer, sameCheckout := WriterFor(p, prev)
	if prev.Worktree || sameCheckout && writer.Worktree {
		cwd = prev.Cwd
	}
	if cwd == "" {
		var err error
		cwd, err = create()
		if err != nil {
			if saveErr := FinishDelivery(ctx, h, p.Delivery, "", "", err, time.Now()); saveErr != nil {
				return "", saveErr
			}
			return "", err
		}
	}
	if cwd != p.Delivery.Target.Cwd {
		p.Delivery.Target.Cwd = cwd
		if _, err := h.Save(ctx, p, p.Revision, time.Now()); err != nil {
			return "", err
		}
	}
	return cwd, nil
}
