package rolepipeline

import (
	"context"
	"crypto/rand"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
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

// DeliveryTargetOwnership verifies that an existing stage-send target session is still actively bound to this open task.
type DeliveryTargetOwnership interface {
	TargetSessionLinked(ctx context.Context, machine assistantwire.RolePipelineMachineID, session assistantwire.RolePipelineSessionID) (owned, known bool)
}

// DeliveryTargetGeneration returns the active link generation for an existing stage-send target session.
type DeliveryTargetGeneration interface {
	TargetSessionLink(ctx context.Context, machine assistantwire.RolePipelineMachineID, session assistantwire.RolePipelineSessionID) (linkedAt time.Time, owned, known bool)
}

// AtomicDeliveryCommitHost atomically verifies active target session ownership and link generation with the
// pipeline CAS commit under the task membership write fence / database transaction.
type AtomicDeliveryCommitHost interface {
	SaveIfTargetLinked(ctx context.Context, p *assistantwire.RolePipeline, expected int64,
		machine assistantwire.RolePipelineMachineID, session assistantwire.RolePipelineSessionID,
		linkedAt, now time.Time) (*assistantwire.RolePipeline, error)
}

func targetSessionLink(ctx context.Context, h DeliveryHost, target assistantwire.RolePipelineStageSession, expectedLinkedAt time.Time) (linkedAt time.Time, owned, known bool) {
	if target.SessionID == "" {
		return time.Time{}, true, true
	}
	if gen, ok := h.(DeliveryTargetGeneration); ok {
		at, active, k := gen.TargetSessionLink(ctx, target.MachineID, target.SessionID)
		if !k {
			return time.Time{}, false, false
		}
		if !active || !expectedLinkedAt.IsZero() && !SameLinkTime(at, expectedLinkedAt) {
			return time.Time{}, false, true
		}
		return at.Truncate(time.Microsecond), true, true
	}
	if checker, ok := h.(DeliveryTargetOwnership); ok {
		active, k := checker.TargetSessionLinked(ctx, target.MachineID, target.SessionID)
		return time.Time{}, active, k
	}
	return time.Time{}, true, true
}

func ownsDelivery(p *assistantwire.RolePipeline, op *assistantwire.RoleStageDelivery) bool {
	if p == nil || op == nil || p.Delivery == nil || p.Delivery.Key != op.Key || p.Current != op.Target.StageIndex {
		return false
	}
	target := p.Delivery.Target
	return p.Delivery.HotSwapKey == op.HotSwapKey && p.Delivery.StartKey == op.StartKey &&
		p.Delivery.SendPending == op.SendPending &&
		p.Delivery.TargetLinkedAt.Equal(op.TargetLinkedAt) && p.Delivery.WorkspaceKey == op.WorkspaceKey &&
		p.Delivery.WorkspaceProtocol == op.WorkspaceProtocol &&
		p.Delivery.WorkspaceLeaseUntil.Equal(op.WorkspaceLeaseUntil) && p.Delivery.WorkspaceReadyAt.Equal(op.WorkspaceReadyAt) &&
		p.Delivery.StartAttemptedAt.Equal(op.StartAttemptedAt) &&
		target.MachineID == op.Target.MachineID && target.SessionID == op.Target.SessionID &&
		target.StageIndex == op.Target.StageIndex && target.At.Equal(op.Target.At)
}

// StillClaimed checks cancellation again after slow workspace preparation.
func StillClaimed(ctx context.Context, h DeliveryHost, op *assistantwire.RoleStageDelivery) bool {
	p, err := h.Load(ctx)
	if err != nil || !h.On(ctx) || !ownsDelivery(p, op) {
		return false
	}
	if settled(p) {
		p.Delivery = nil
		_, _ = h.Save(ctx, p, p.Revision, time.Now())
		return false
	}
	if _, owned, known := targetSessionLink(ctx, h, op.Target, op.TargetLinkedAt); !known || !owned {
		return false
	}
	return delivering(p) && !deliveryBlocked(p, taskFactsOf(h, ctx))
}

// The owner verification prompt stays open until its producer handoff and
// feed item commit. Only the claim saved with that exact feedback round may
// proceed through its own prompt. All independent gates still apply.
func deliveryBlocked(p *assistantwire.RolePipeline, facts TaskFacts) bool {
	if d := p.Delivery; facts.DecisionOpen && facts.VerificationKey != "" && d != nil &&
		p.State == assistantwire.RolePipelineStateRework && d.PriorState == p.State && len(p.Reworks) > 0 &&
		d.HotSwapKey == "" && deliveryRecovery(p, d.Key) == nil {
		last := p.Reworks[len(p.Reworks)-1]
		if last.RequestKey == facts.VerificationKey && last.Round == p.ReworkRounds && last.ToStage == p.Current &&
			d.Target.StageIndex == p.Current && last.At.Equal(d.Target.At) {
			facts.DecisionOpen = false
		}
	}
	return factsBlockAuto(facts)
}

func settled(p *assistantwire.RolePipeline) bool {
	return !p.ArchivedAt.IsZero() || isTerminalState(p)
}

func delivering(p *assistantwire.RolePipeline) bool {
	return p != nil && !p.HandedOffToSupervisor && p.ArchivedAt.IsZero() && p.Current >= 0 && p.Current < len(p.Stages) && (p.State == assistantwire.RolePipelineRunning || p.State == assistantwire.RolePipelineStateRework)
}

func sameStageLaunch(p, cur *assistantwire.RolePipeline) bool {
	if !sameStageRound(p, cur) || pendingHotSwapKey(p, p.Current) != pendingHotSwapKey(cur, cur.Current) {
		return false
	}
	a, b := p.Stages[p.Current], cur.Stages[cur.Current]
	return a.Role == b.Role && a.Runtime == b.Runtime && a.Launcher == b.Launcher && a.Model == b.Model &&
		a.ReadOnly == b.ReadOnly && a.Worktree == b.Worktree && a.VerifyGeneration == b.VerifyGeneration &&
		a.Kind == b.Kind && a.Prompt == b.Prompt && a.Contract == b.Contract &&
		!PersonalStage(cur) && len(b.ParallelRoles) == 0
}

func startTransportKey(op *assistantwire.RoleStageDelivery) proto.StartIdempotencyKey {
	if op.StartKey != "" {
		return op.StartKey
	}
	return op.Key
}

// Only the owner of this exact preparation or start attempt may advance
// it. In particular, a slow workspace creator cannot overwrite a takeover.
func updateStageStart(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, now time.Time,
	change func(*assistantwire.RolePipeline)) (*assistantwire.RolePipeline, error) {
	saved, _, err := Update(func() (*assistantwire.RolePipeline, error) { return h.Load(ctx) },
		func(cur *assistantwire.RolePipeline, rev int64, at time.Time) (*assistantwire.RolePipeline, error) {
			return h.Save(ctx, cur, rev, at)
		}, now, func(cur *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
			if !h.On(ctx) || !sameStageLaunch(p, cur) || !ownsDelivery(cur, p.Delivery) || deliveryBlocked(cur, taskFactsOf(h, ctx)) {
				return assistantwire.RolePipelineDecision{}, false, ErrConflict
			}
			change(cur)
			if !delivering(cur) {
				return assistantwire.RolePipelineDecision{}, false, ErrConflict
			}
			return assistantwire.RolePipelineDecision{}, true, nil
		})
	return saved, err
}

// Preparation can be reclaimed after a crash. Submission cannot: a lost
// worker reply must first be reconciled with the node's receipt.
func claimStartStep(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, prepare bool, now time.Time) error {
	op := p.Delivery
	if !op.StartAttemptedAt.IsZero() || op.WorkspaceLeaseUntil.After(now) ||
		prepare && !op.WorkspaceReadyAt.IsZero() || !prepare && !op.WorkspaceLeaseUntil.IsZero() {
		return ErrConflict
	}
	saved, err := updateStageStart(ctx, h, p, now, func(cur *assistantwire.RolePipeline) {
		if prepare {
			// Keep this identity across lease takeovers and worker transport rotations.
			if cur.Delivery.WorkspaceKey == "" {
				cur.Delivery.WorkspaceKey = rand.Text()
				cur.Delivery.WorkspaceProtocol = assistantwire.WorkspacePreparing
			}
			cur.Delivery.WorkspaceLeaseUntil = now.Add(recoveryClaimLease)
		} else {
			cur.Delivery.StartAttemptedAt = now
		}
	})
	if err == nil {
		*op = *saved.Delivery
	}
	return err
}

func deliveryRecovery(p *assistantwire.RolePipeline, key proto.StartIdempotencyKey) *assistantwire.RolePipelineRecoveryOp {
	for i := range p.RecoveryOps {
		op := &p.RecoveryOps[i]
		if op.EffectKey == string(key) && op.DocCreatedAt.Equal(p.CreatedAt) &&
			(op.Action == assistantwire.RolePipelineRecoveryActionRetryStage || op.Action == assistantwire.RolePipelineRecoveryActionUnblock) {
			return op
		}
	}
	return nil
}

// ClaimDelivery fences concurrent dispatchers before the node sees any work.
func ClaimDelivery(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, target assistantwire.RolePipelineStageSession, previous assistantwire.RolePipelineSessionID, now time.Time) (*assistantwire.RolePipeline, error) {
	return ClaimDeliveryWithKey(ctx, h, p, target, previous, "", now)
}

// ClaimDeliveryWithKey fences concurrent dispatchers using a caller-chosen stable idempotency key (empty generates
// one), so a recovered handoff reuses the same node-side deduplication key instead of sending under a new one.
func ClaimDeliveryWithKey(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, target assistantwire.RolePipelineStageSession, previous assistantwire.RolePipelineSessionID, key string, now time.Time) (*assistantwire.RolePipeline, error) {
	prev, _ := PriorStageSession(p)
	if previous != "" && prev.SessionID != previous {
		prev = LiveStageSession(p, target.MachineID, previous, "", target.Cwd)
	}
	return claimStageDelivery(ctx, h, p, target, previous, key, now, prev)
}

func claimStageDelivery(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, target assistantwire.RolePipelineStageSession, previous assistantwire.RolePipelineSessionID, key string, now time.Time, from assistantwire.RolePipelineStageSession) (*assistantwire.RolePipeline, error) {
	if !h.On(ctx) || !delivering(p) || p.Current != target.StageIndex || p.Delivery != nil || factsBlockAuto(taskFactsOf(h, ctx)) {
		return nil, ErrConflict
	}
	next := Clone(p)
	target.At = now
	deliveryKey := proto.StartIdempotencyKey(textfmt.Clip(textfmt.OneLine(key), 200))
	if deliveryKey == "" {
		deliveryKey = proto.NewStartIdempotencyKey(now)
	}
	next.HandoffPending = false
	next.Delivery = &assistantwire.RoleStageDelivery{Key: deliveryKey, PriorState: p.State, Target: target, Previous: previous, HotSwapKey: pendingHotSwapKey(next, target.StageIndex)}
	if recovery := deliveryRecovery(next, deliveryKey); recovery != nil {
		if !recovery.Pending || recovery.DeliveryTarget != nil || !recoveryTargetMatches(next, *recovery) {
			return nil, ErrConflict
		}
		recovery.DeliveryTarget = &target
	}
	if target.SessionID != "" {
		if linkedAt, owned, known := targetSessionLink(ctx, h, target, time.Time{}); !known {
			return nil, ErrTaskFactsUnavailable
		} else if !owned {
			return nil, ErrConflict
		} else {
			next.Delivery.TargetLinkedAt = linkedAt
		}
		next.Delivery.SendPending = true
	}
	if target.SessionID == "" && from.MachineID != "" {
		next.Delivery.StartFrom = &from
	}
	return h.Save(ctx, next, p.Revision, now)
}

// PrepareDelivery attaches a durable handoff claim to next before it is saved, so the rework state and the locked
// routing intent commit with the same compare-and-set write. It does not touch the store.
func PrepareDelivery(next *assistantwire.RolePipeline, target assistantwire.RolePipelineStageSession, previous assistantwire.RolePipelineSessionID, now time.Time) error {
	if !delivering(next) || next.Current != target.StageIndex || next.Delivery != nil {
		return ErrConflict
	}
	target.At = now
	next.HandoffPending = false
	next.Delivery = &assistantwire.RoleStageDelivery{Key: proto.NewStartIdempotencyKey(now), PriorState: next.State, Target: target, Previous: previous, HotSwapKey: pendingHotSwapKey(next, target.StageIndex)}
	return nil
}

func releaseDelivery(ctx context.Context, h DeliveryHost, machine assistantwire.RolePipelineMachineID, session assistantwire.RolePipelineSessionID) error {
	if checked, ok := h.(interface {
		ReleaseDelivery(context.Context, assistantwire.RolePipelineMachineID, assistantwire.RolePipelineSessionID) error
	}); ok {
		return checked.ReleaseDelivery(ctx, machine, session)
	}
	h.Release(ctx, machine, session)
	return nil
}

// FinishDelivery commits only the operation that still owns the stage. An unknown
// outcome stays claimed until the node confirms it. Never replay a write here.
func FinishDelivery(ctx context.Context, h DeliveryHost, op *assistantwire.RoleStageDelivery, session assistantwire.RolePipelineSessionID, agent string, refusal error, now time.Time) error {
	p, err := h.Load(ctx)
	if err != nil {
		return err
	}
	if !h.On(ctx) || !ownsDelivery(p, op) {
		return ErrConflict
	}
	target := p.Delivery.Target
	p.Delivery = nil
	if settled(p) {
		if target.SessionID == "" && session != "" && session != op.Previous {
			if err := releaseDelivery(ctx, h, target.MachineID, session); err != nil {
				return err
			}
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
		in := assistantwire.RolePipelineReceipt{StageIndex: p.Current, Kind: assistantwire.RoleReceiptBlocked, Summary: refusal.Error()}
		if session != "" || target.SessionID != "" {
			in.NotStarted = assistantwire.RolePipelineAgentNotTaken
		} else {
			in.NotStarted, in.StartRefusal = notStartedKind(refusal)
		}
		_, err = Decide(p, in, now)
		if err != nil {
			return err
		}
		if recovery := deliveryRecovery(p, op.Key); recovery != nil && recovery.DeliveredAt.IsZero() &&
			(len(recovery.RetiredSeats) == 0 || !recovery.SeatsReleasedAt.IsZero()) {
			// An authoritative refusal closes this key unsuccessfully, including
			// claims an older manager had marked complete before the RPC.
			recovery.Pending, recovery.Stale = false, true
			recovery.ClaimedAt, recovery.ClaimUntil, recovery.CompletedAt = time.Time{}, time.Time{}, time.Time{}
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
	bindAt := now
	if floor := stageEnteredAt(p); bindAt.Before(floor) {
		bindAt = floor
	}
	BindStageSession(p, target, bindAt)
	if recovery := deliveryRecovery(p, op.Key); recovery != nil {
		// Commit the dispatch kind and receipt in the same CAS as the stage
		// binding. A crash before recovery settlement cannot turn a start
		// into a send to the just-created session.
		original := op.Target
		recovery.DeliveryTarget = &original
		recovery.DeliveredAt, recovery.DeliveredSession = now, target.SessionID
	}
	if swap := pendingHotSwap(p, p.Current); swap != nil && ownsHotSwapDelivery(op, *swap) {
		swap.HandoffSent = true
	}
	if _, err = h.Save(ctx, p, p.Revision, now); err != nil {
		// Cancellation can be followed by a replacement while Link is in flight.
		if cur, e := h.Load(ctx); e == nil && cur != nil && (settled(cur) || !cur.CreatedAt.Equal(p.CreatedAt)) &&
			op.Target.SessionID == "" && !StageBoundToAgent(cur, target.MachineID, target.SessionID) {
			return errors.Join(err, releaseDelivery(ctx, h, target.MachineID, target.SessionID))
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

// ReconcileDelivery checks the node before adopting or retrying a start. A
// missing receipt alone cannot establish that a submitted request never ran.
func ReconcileDelivery(ctx context.Context, h RecoveryHost, p *assistantwire.RolePipeline, now time.Time, managers ...ManagerHost) error {
	if !h.On(ctx) || p == nil {
		return nil
	}
	if p.Delivery == nil {
		if needsStageHandoff(p) {
			return reconcilePendingHandoff(ctx, h, p, managers...)
		}
		if NeedsReceiptWatch(p) || automaticNudgeNeedsProbe(p) {
			return SelfHealReceiptMissing(ctx, h, p, now)
		}
		return nil
	}
	op := p.Delivery
	if op.SendPending {
		if recovery := deliveryRecovery(p, op.Key); recovery != nil {
			if !settled(p) && recovery.Pending && !recovery.Stale && !claimReady(*recovery, now) {
				return nil
			}
			// A crash or late gate before the final send authorization leaves no device effect.
			// Restore the pending recovery so it can retry under the same key once unblocked.
			return resetUnsubmittedSend(ctx, h, Clone(p), now)
		}
		facts := taskFactsOf(h, ctx)
		if settled(p) || taskFactsClosed(facts) || p.HandedOffToSupervisor {
			return resetUnsubmittedSend(ctx, h, Clone(p), now)
		}
		if len(managers) == 0 || !delivering(p) || deliveryBlocked(p, facts) {
			return nil
		}
		return SendClaimedStage(ctx, h, op, StageMessageFor(managers[0], ctx, string(p.TodoID), p, op.Target.StageIndex), managers[0].Unknown)
	}
	target := op.Target
	unsent := op.StartFrom != nil && op.StartAttemptedAt.IsZero()
	// An unkeyed checkout can outlive both the preparation lease and the
	// worker transport. Neither expiry authorizes another creation.
	legacyPending := op.WorkspaceProtocol == assistantwire.WorkspaceLegacy && op.WorkspaceReadyAt.IsZero()
	if unsent && (op.WorkspaceLeaseUntil.After(now) || legacyPending) && !settled(p) {
		return nil
	}
	since := target.At
	if !op.StartAttemptedAt.IsZero() {
		since = op.StartAttemptedAt
	}
	if delivering(p) && !unsent && now.Sub(since) > 5*time.Minute {
		waiting := Clone(p)
		waiting.State, waiting.BlockedAt = assistantwire.RolePipelineNeedsUser, now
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
		err := h.Call(read, string(target.MachineID), proto.MethodStartStatus, proto.StartStatusParams{IdempotencyKey: startTransportKey(op)}, &status)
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
		if status.State != proto.StartStatusUnknown || !unsent && !status.RetrySafe {
			return nil
		}
		if op.StartFrom != nil && !settled(p) {
			if len(managers) == 0 || deliveryBlocked(p, taskFactsOf(h, ctx)) {
				return nil
			}
			if status.RetrySafe {
				// The node has closed the old key's launch window and proved no
				// worker was created. Persist its replacement before any RPC.
				p, err = updateStageStart(ctx, h, p, now, func(cur *assistantwire.RolePipeline) {
					if cur.State == assistantwire.RolePipelineNeedsUser {
						cur.State, cur.BlockedAt = cur.Delivery.PriorState, time.Time{}
					}
					cur.Delivery.StartKey = proto.NewStartIdempotencyKey(now)
					cur.Delivery.StartAttemptedAt = time.Time{}
					cur.Delivery.WorkspaceLeaseUntil = time.Time{}
				})
				if err != nil {
					return err
				}
			} else if issued, err := startTransportKey(op).IssuedAt(); err != nil || now.Sub(issued) >= proto.StartIdempotencyKeep || !delivering(p) {
				return nil // local age alone cannot authorize a replacement key
			}
			return replayStageStart(ctx, managers[0], p, now)
		}
		if !status.RetrySafe && !settled(p) || now.Sub(target.At) < 5*time.Minute {
			return nil
		}
	}
	return FinishDelivery(ctx, h, op, "", "", errors.New("the computer did not receive the stage handoff"), now)
}

// SendStage uses the same operation key for sending and later echo lookup.
func SendStage(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, target assistantwire.RolePipelineStageSession, text string, unknown func(error) bool) error {
	return SendStageWithKey(ctx, h, p, target, text, unknown, "")
}

// SendStageWithKey sends the stage message under the caller's stable key (empty generates one), so a retried
// recovery reuses the same client message id the node deduplicates.
func SendStageWithKey(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, target assistantwire.RolePipelineStageSession, text string, unknown func(error) bool, key string) error {
	claimed, err := ClaimDeliveryWithKey(ctx, h, p, target, "", key, time.Now())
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
	switch {
	case op.SendPending:
		var err error
		op, err = authorizeStageSend(ctx, h, op, time.Now())
		if err != nil || op == nil {
			return err
		}
	default:
		if !StillClaimed(ctx, h, op) {
			return ErrConflict
		}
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

func resetUnsubmittedSend(ctx context.Context, h DeliveryHost, p *assistantwire.RolePipeline, now time.Time) error {
	if recovery := deliveryRecovery(p, p.Delivery.Key); recovery != nil {
		recovery.DeliveryTarget = nil
	}
	p.Delivery = nil
	_, err := h.Save(ctx, p, p.Revision, now)
	return err
}

func authorizeStageSend(ctx context.Context, h DeliveryHost, op *assistantwire.RoleStageDelivery, now time.Time) (*assistantwire.RoleStageDelivery, error) {
	p, err := h.Load(ctx)
	if err != nil {
		return nil, err
	}
	if !h.On(ctx) || !ownsDelivery(p, op) {
		return nil, ErrConflict
	}
	hasRecovery := deliveryRecovery(p, op.Key) != nil
	if settled(p) {
		return nil, errors.Join(errRecoveryStale, resetUnsubmittedSend(ctx, h, p, now))
	}
	if !delivering(p) {
		if hasRecovery || p.HandedOffToSupervisor {
			return nil, errors.Join(ErrConflict, resetUnsubmittedSend(ctx, h, p, now))
		}
		return nil, ErrConflict
	}
	facts := taskFactsOf(h, ctx)
	if deliveryBlocked(p, facts) {
		if taskFactsClosed(facts) {
			return nil, errors.Join(errRecoveryStale, resetUnsubmittedSend(ctx, h, p, now))
		}
		var rerr error
		if hasRecovery {
			rerr = resetUnsubmittedSend(ctx, h, p, now)
		}
		if facts.ReadFailed {
			return nil, errors.Join(ErrTaskFactsUnavailable, rerr)
		}
		return nil, errors.Join(ErrConflict, rerr)
	}
	if _, owned, known := targetSessionLink(ctx, h, op.Target, op.TargetLinkedAt); !known {
		return nil, ErrTaskFactsUnavailable
	} else if !owned {
		return nil, handleUnlinkedStageDelivery(ctx, h, p, op, hasRecovery, now)
	}
	next := Clone(p)
	next.Delivery.SendPending = false
	var saved *assistantwire.RolePipeline
	if atomicCommit, ok := h.(AtomicDeliveryCommitHost); ok {
		saved, err = atomicCommit.SaveIfTargetLinked(ctx, next, p.Revision, op.Target.MachineID, op.Target.SessionID, op.TargetLinkedAt, now)
		if errors.Is(err, ErrTargetSessionNotLinked) {
			return nil, handleUnlinkedStageDelivery(ctx, h, nil, op, hasRecovery, now)
		}
	} else {
		saved, err = h.Save(ctx, next, p.Revision, now)
	}
	if err != nil {
		return nil, err
	}
	return saved.Delivery, nil
}

func handleUnlinkedStageDelivery(ctx context.Context, h DeliveryHost, loaded *assistantwire.RolePipeline,
	op *assistantwire.RoleStageDelivery, hasRecovery bool, now time.Time) error {
	for attempt := 0; attempt < casAttempts; attempt++ {
		p := loaded
		loaded = nil
		if p == nil {
			var err error
			p, err = h.Load(ctx)
			if err != nil {
				return err
			}
		}
		if !h.On(ctx) || !ownsDelivery(p, op) {
			return ErrConflict
		}
		next := Clone(p)
		if hasRecovery || deliveryRecovery(next, op.Key) != nil {
			if err := resetUnsubmittedSend(ctx, h, next, now); errors.Is(err, ErrConflict) {
				continue
			} else {
				return errors.Join(ErrConflict, err)
			}
		}
		next.Delivery = nil
		if _, err := Decide(next, assistantwire.RolePipelineReceipt{
			StageIndex: next.Current,
			Kind:       assistantwire.RoleReceiptBlocked,
			Summary:    ErrTargetSessionNotLinked.Error(),
		}, now); err != nil {
			return err
		}
		if _, err := h.Save(ctx, next, p.Revision, now); errors.Is(err, ErrConflict) {
			continue
		} else {
			return errors.Join(ErrConflict, err)
		}
	}
	return ErrConflict
}

// needsStageHandoff reports whether an active non-parallel stage owes its initial
// handoff or role-swap dispatch before an Agent is bound for this round.
func needsStageHandoff(p *assistantwire.RolePipeline) bool {
	if !delivering(p) || p.Delivery != nil || parallelStageOf(p) {
		return false
	}
	if PersonalStage(p) {
		if p.PersonalTurn != nil {
			return false
		}
		return p.HandoffPending || p.Current > 0 || len(p.Reworks) > 0
	}
	if p.HandoffPending {
		return true
	}
	if swap := pendingHotSwap(p, p.Current); swap != nil {
		ss, ok := StageSessionFor(p, p.Current)
		if !ok || !ss.At.After(swap.At) {
			return true
		}
	}
	if p.Current > 0 || p.State == assistantwire.RolePipelineStateRework && len(p.Reworks) > 0 {
		return !boundThisRound(p)
	}
	return false
}

func reconcilePendingHandoff(ctx context.Context, h RecoveryHost, p *assistantwire.RolePipeline, managers ...ManagerHost) error {
	if len(managers) == 0 || hasPendingRecovery(p) || factsBlockAuto(taskFactsOf(h, ctx)) {
		return nil
	}
	cur, err := h.Load(ctx)
	if err != nil {
		return err
	}
	if cur == nil || !sameStageRound(p, cur) || !needsStageHandoff(cur) || hasPendingRecovery(cur) {
		return nil
	}
	if factsBlockAuto(taskFactsOf(h, ctx)) {
		return nil
	}
	err = DispatchStage(ctx, managers[0], string(cur.TodoID), cur)
	if errors.Is(err, ErrConflict) {
		if latest, lerr := h.Load(ctx); lerr == nil && (latest == nil || !sameStageRound(cur, latest) || !needsStageHandoff(latest)) {
			return nil
		}
	}
	return err
}

// Outstanding snapshots only unresolved deliveries while the manager holds its cache lock.
func Outstanding(byTodo map[string]*assistantwire.RolePipeline) map[string]*assistantwire.RolePipeline {
	return outstanding(byTodo, Clone)
}

// outstanding is Outstanding with the copy function that suits the documents of byTodo.
func outstanding(byTodo map[string]*assistantwire.RolePipeline, copyDoc func(*assistantwire.RolePipeline) *assistantwire.RolePipeline) map[string]*assistantwire.RolePipeline {
	var out map[string]*assistantwire.RolePipeline
	for id, p := range byTodo {
		if p != nil && (p.Delivery != nil || needsStageHandoff(p) || NeedsReceiptWatch(p) || automaticNudgeNeedsProbe(p) || hasPendingRecovery(p) || PendingParallelStarts(p) || mayHandOver(p)) {
			if out == nil {
				out = map[string]*assistantwire.RolePipeline{}
			}
			out[id] = copyDoc(p)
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
			return "", err
		}
	}
	if cwd != p.Delivery.Target.Cwd || !p.Delivery.WorkspaceLeaseUntil.IsZero() {
		// Persist the checkout and relinquish preparation in one write. A
		// restart can now submit without creating another checkout.
		ready := time.Now().UTC()
		saved, _, err := Update(func() (*assistantwire.RolePipeline, error) { return h.Load(ctx) },
			func(cur *assistantwire.RolePipeline, expected int64, now time.Time) (*assistantwire.RolePipeline, error) {
				return h.Save(ctx, cur, expected, now)
			}, ready, func(cur *assistantwire.RolePipeline) (assistantwire.RolePipelineDecision, bool, error) {
				if !sameStageLaunch(p, cur) || !ownsDelivery(cur, p.Delivery) || !delivering(cur) {
					return assistantwire.RolePipelineDecision{}, false, ErrConflict
				}
				cur.Delivery.Target.Cwd = cwd
				cur.Delivery.WorkspaceLeaseUntil = time.Time{}
				cur.Delivery.WorkspaceReadyAt = ready
				return assistantwire.RolePipelineDecision{}, true, nil
			})
		if err != nil {
			// A checkout exists. Keep the claim so a retry can recover the
			// node receipt even when this write never committed.
			return cwd, err
		}
		*p.Delivery = *saved.Delivery
	}
	return cwd, nil
}

// SameLinkTime compares the exact assignment at the store's timestamp precision.
func SameLinkTime(a, b time.Time) bool {
	return a.Truncate(time.Microsecond).Equal(b.Truncate(time.Microsecond))
}
