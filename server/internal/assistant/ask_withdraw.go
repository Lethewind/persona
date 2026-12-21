package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

var (
	errWithdrawnByOrigin   = errors.New("the question was withdrawn by its originating conversation")
	askUserWithdrawnResult = approvaldurable.AskUserWithdrawnResult
)

func (qs *questions) recordTerminalLocked(ix proto.Interaction, status, reason string) {
	if ix.ID == "" || ix.ToolName != "ask_user" && !approvaldurable.ParkWatchOwnCard(ix) || status == "" || status == "pending" {
		return
	}
	qs.terminal.Record(ix, status, reason)
	q := qs.m[ix.ID]
	qs.cards.End(ix.ID, status == "cancelled" && (reason != "" || q != nil && q.withdrawn), time.Now())
}

func isOwnerEngagedLocked(a *approvaldurable.Prepared) bool {
	return a.Attempt != nil || a.Paused || a.TurnActive || a.QuestionSeq > a.AnsweredSeq || a.AcceptedSeq > a.AnsweredSeq || len(a.ChannelRuns) > 0
}

func physicalCallerOf(ctx context.Context, machine, session string) (string, string) {
	if c, ok := ctx.Value(logicalAuthenticatedKey{}).(logicalAuthenticated); ok && c.Machine == machine && c.Session == session {
		return c.PhysicalMachine, c.PhysicalSession
	}
	return machine, session
}

func (s *Service) hasActiveClarificationReplacement(id, replacement string) bool {
	if id == "" || replacement == "" {
		return false
	}
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	p := s.fleet.interactions[id]
	return p != nil && p.prepared != nil && p.prepared.Clarified && p.prepared.QuestionSeq > 0 && !p.claimed && !p.prepared.Terminal && p.prepared.Op.Replacement == replacement
}

func (s *Service) toolAskUserWithdraw(ctx context.Context, machine, self string, args json.RawMessage) (string, error) {
	id, reason, err := approvaldurable.ParseWithdrawArgs(self, args, func(r string) string { return clip(oneLine(r), 120) })
	if err != nil {
		return "", err
	}
	s.loadAskLater(ctx)
	s.questions.mu.Lock()
	if q := s.questions.m[id]; q != nil {
		if approvaldurable.MessageSendOwnCard(q.ix) {
			qIx := q.ix
			s.questions.mu.Unlock()
			return s.withdrawOneShotMessageSend(ctx, machine, self, qIx, q, reason)
		}
		if err := approvaldurable.ValidateAskUserOrigin(q.ix, machine, self); err != nil {
			s.questions.mu.Unlock()
			return "", err
		}
		if out, ended := approvaldurable.EndedAskQuestionResult(id, q.withdrawn, q.withdrawnReason, q.userSpoke, !q.later && len(q.answer) > 0); ended {
			s.questions.mu.Unlock()
			return out, nil
		}
		q.withdrawn, q.withdrawnReason = true, reason
		ix, later := q.ix, q.later
		s.questions.mu.Unlock()
		return approvaldurable.RunQuestionWithdraw(ctx, ix, safeInteractionSummary(ix), later, reason, errNotPending, s.resolve, s.endedStatus,
			func(ended string) {
				s.questions.mu.Lock()
				q.withdrawn, q.withdrawnReason = false, ""
				if ended != "" {
					s.questions.recordTerminalLocked(ix, ended, "")
				}
				s.questions.mu.Unlock()
			},
			func(cancelRes proto.Resolution) bool {
				return s.deliverWithdrawnQuestion(q, ix, cancelRes, reason, true, true)
			},
			func(cancelRes proto.Resolution) {
				s.questions.mu.Lock()
				if !later {
					select {
					case q.answer <- cancelRes:
					default:
					}
				} else {
					s.questions.cards.End(ix.ID, true, time.Now())
					delete(s.questions.m, ix.ID)
				}
				s.questions.recordTerminalLocked(ix, "cancelled", reason)
				s.questions.mu.Unlock()
				if later {
					s.forgetAskLater(ctx, ix.ID)
					s.publish(context.WithoutCancel(ctx))
				}
				s.autopull.ObserveCard(ix, "cancelled", proto.Resolution{Dismiss: true, Reason: proto.DismissedWithdrawn})
				s.logf("ask_user %s: withdrawn by its conversation %s", ix.ID, short(self))
			},
		)
	}
	hasTerm, origin, session, status, why := s.questions.terminal.Lookup(id)
	s.questions.mu.Unlock()

	if ix, ok := s.pendingIx(id); ok {
		if approvaldurable.MessageSendOwnCard(ix) {
			return s.withdrawMessageSend(ctx, machine, self, id, reason)
		}
		return approvaldurable.WithdrawPendingAskCard(ctx, ix, machine, self, safeInteractionSummary(ix), reason, errNotPending, s.resolve, s.endedStatus, s.recordTerminalAsk)
	}
	out, routeMsg, err := s.approvalDurable().LookupNonLiveWithdraw(ctx, id, machine, self, hasTerm, origin, session, status, why)
	if routeMsg {
		return s.withdrawMessageSend(ctx, machine, self, id, reason)
	}
	return out, err
}

func (s *Service) deliverWithdrawnQuestion(q *question, ix proto.Interaction, cancelRes proto.Resolution, reason string, record, revertOnFull bool) bool {
	s.questions.mu.Lock()
	defer s.questions.mu.Unlock()
	select {
	case q.answer <- cancelRes:
		if record {
			s.autopull.ObserveCard(ix, "cancelled", proto.Resolution{Dismiss: true, Reason: proto.DismissedWithdrawn})
			s.questions.recordTerminalLocked(ix, "cancelled", reason)
		}
		return true
	default:
		if revertOnFull {
			q.withdrawn, q.withdrawnReason = false, ""
		}
		return false
	}
}

func (s *Service) withdrawOneShotMessageSend(ctx context.Context, machine, self string, qIx proto.Interaction, q *question, reason string) (string, error) {
	physM, physS := physicalCallerOf(ctx, machine, self)
	return s.approvalDurable().WithdrawOneShotMessageSend(ctx, qIx, physM, physS, reason, s.physicalAliases, errNotPending,
		func() (string, string) {
			s.questions.mu.Lock()
			defer s.questions.mu.Unlock()
			st, prev := approvaldurable.ClassifyOneShotClaim(s.questions.m[qIx.ID] == q, q.withdrawn, q.withdrawnReason, len(q.answer) > 0)
			if st == "claimed" {
				q.withdrawn, q.withdrawnReason = true, reason
			}
			return st, prev
		},
		s.resolve, s.endedStatus,
		func() { s.questions.mu.Lock(); q.withdrawn, q.withdrawnReason = false, ""; s.questions.mu.Unlock() },
		func(res proto.Resolution) bool { return s.deliverWithdrawnQuestion(q, qIx, res, reason, false, true) },
		func(res proto.Resolution) { _ = s.deliverWithdrawnQuestion(q, qIx, res, reason, false, false) },
	)
}

func (s *Service) recordTerminalAsk(ix proto.Interaction, status, reason string) {
	s.questions.mu.Lock()
	s.questions.recordTerminalLocked(ix, status, reason)
	s.questions.mu.Unlock()
}

func (s *Service) withdrawMessageSend(ctx context.Context, machine, self, id, reason string) (string, error) {
	physM, physS := physicalCallerOf(ctx, machine, self)
	release := approvaldurable.Once(s.lockInteractionAdmission(id))
	defer release()
	var livePtr *proto.Interaction
	if liveIx, ok := s.pendingIx(id); ok {
		livePtr = &liveIx
	}
	return s.approvalDurable().WithdrawMessageSend(ctx, id, physM, physS, reason, s.physicalAliases, livePtr, release, func() (string, proto.Interaction, bool, <-chan struct{}, func(), func()) {
		s.fleet.mu.Lock()
		p := s.fleet.interactions[id]
		if p == nil || p.prepared == nil {
			s.fleet.mu.Unlock()
			return "none", proto.Interaction{}, false, nil, nil, nil
		}
		a := p.prepared
		if a.Terminal || p.claimed {
			done := p.resolved
			s.fleet.mu.Unlock()
			return "settled", p.ix, a.Durable != nil, done, nil, nil
		}
		if a.Attempt != nil && a.Attempt.ClientMsgID == "" && a.Attempt.Text == "" {
			wait := a.Attempt.Done
			s.fleet.mu.Unlock()
			return "wait", p.ix, a.Durable != nil, wait, nil, nil
		}
		if isOwnerEngagedLocked(a) {
			s.fleet.mu.Unlock()
			return "owner_engaged", p.ix, a.Durable != nil, nil, nil, nil
		}
		fence := &approvaldurable.ClarifyAttempt{Done: make(chan struct{})}
		a.Attempt = fence
		ix, hasDurable := p.ix, a.Durable != nil
		s.fleet.mu.Unlock()
		return "fenced", ix, hasDurable, nil,
			func() { s.commitWithdrawnPrepared(p, fence, reason) },
			func() {
				s.fleet.mu.Lock()
				if a.Attempt == fence {
					a.Attempt = nil
				}
				close(fence.Done)
				s.fleet.mu.Unlock()
			}
	}, s.approvalJournalAborted, func(ix proto.Interaction, r proto.Resolution) { s.notifyInteractionEnded(ix, r, "cancelled") })
}

func (s *Service) commitWithdrawnPrepared(p *pending, fence *approvaldurable.ClarifyAttempt, reason string) {
	s.fleet.mu.Lock()
	a := p.prepared
	if a.Attempt == fence {
		a.Attempt = nil
	}
	r := proto.Resolution{Dismiss: true, Reason: proto.DismissedWithdrawn}
	a.Terminal, p.claimed = true, true
	a.FinalStatus, a.ReportStatus, p.endedBy = "cancelled", "cancelled", db.EndedByWithdrawn
	p.resolution, a.Result = &r, r
	a.Outcome = approvalops.Outcome{Text: approvaldurable.WithdrawnPreparedOutcomeText(p.ix.ID, reason)}
	a.TerminalErr = approvaldurable.TerminalNoticeFor(p.ix, "cancelled", r, nil)
	stopPreparedTimersLocked(a)
	if p.resolved == nil {
		p.resolved = make(chan struct{})
	}
	close(fence.Done)
	s.fleet.mu.Unlock()
	_ = s.finishPrepared(p, "cancelled")
}
