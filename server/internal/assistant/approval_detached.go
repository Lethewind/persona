package assistant

import (
	"context"
	"errors"
	"fmt"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/commandgate"
	"github.com/nwverse/persona/server/internal/proto"
)

// wrapEditedExecutionError appends the owner's approved edited_text notice to a downstream execution error.
var wrapEditedExecutionError = commandgate.WrapEditedExecutionError

// putDetachedGrant is the root adapter for the durable one-time grant book
// (approvaldurable.DetachedGrantBook), which owns the fingerprint, idempotency,
// TTL, capacity and fail-closed persistence rules.
func (s *Service) putDetachedGrant(ctx context.Context, ix proto.Interaction, r proto.Resolution) error {
	return s.approvals.Detached.Put(ctx, s.store(), ix, r)
}

// consumeDetachedGrant adapts the book's ordered matching and single-consume
// persistence to the root's approval journal and inline-result retirement.
func (s *Service) consumeDetachedGrant(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
	// The journal lookup records the winning candidate's entry so the inline
	// retire hook can remove that same record. Consume calls the lookup at most
	// once for the candidate it goes on to consume.
	var journal approvaldurable.JournalEntry
	return s.approvals.Detached.Consume(ctx, s.store(), ix,
		func(ctx context.Context, id, fingerprint string, createdAt time.Time) (string, string, bool, bool, error) {
			entry, found, err := s.approvalJournalGrantRecord(ctx, id, fingerprint, createdAt)
			journal = entry
			return entry.Status, entry.Result, entry.Finalized, found, err
		},
		func(ctx context.Context, sessionID, id string, matchContinuation func(digest string, cutoff time.Time) bool) {
			s.retireInlineApprovalResult(ctx, sessionID, id, matchContinuation, journal)
		},
	)
}

// Older entries have only an update-time cutoff. The original node can replay
// with a fresh display timestamp; use the creation time of its exact stored call.
func (s *Service) detachedReplayJournal(ctx context.Context, ix proto.Interaction) (approvaldurable.JournalEntry, bool, error) {
	entry, found, err := s.approvalJournalRecord(ctx, ix)
	if found || err != nil {
		return entry, found, err
	}
	legacy, found, err := s.findApprovalJournal(ctx, func(a approvaldurable.JournalEntry) bool {
		return a.ID == ix.ID && a.MachineID == ix.MachineID && a.SessionID == ix.SessionID &&
			a.CreatedAt.IsZero() && a.Fingerprint == ""
	})
	if !found || err != nil {
		return approvaldurable.JournalEntry{}, false, err
	}
	st, ok := s.store().(interactionRecorder)
	if !ok {
		return approvaldurable.JournalEntry{}, false, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	rec, err := st.InteractionRecord(readCtx, ix.ID)
	if err != nil || rec == nil || !sameApprovalOccurrence(ix, rec.Interaction) {
		return approvaldurable.JournalEntry{}, false, err
	}
	return legacy, legacy.Matches(rec.Interaction), nil
}

// journaledDetachedReplay handles a recovered original before it can reach an
// Always rule or register a fresh executable operation. An active process-local
// prepared approval is not recovered: its reconnecting hook keeps the ordinary
// prepared waiter. The returned resolution is always non-executing, even if an
// older terminal database row contained an Allow.
func (s *Service) journaledDetachedReplay(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
	entry, found, err := s.detachedReplayJournal(ctx, ix)
	if err != nil || !found {
		return proto.Resolution{}, false, err
	}
	// An original hook may reconnect before either startup pass. It has
	// already released its turn and must never spend the continuation itself.
	if !entry.Live && entry.UnansweredDetached() {
		waiting, err := s.retainDetachedWaiting(ctx, entry)
		if err == nil && waiting && !s.ownsDetachedWaiting(entry) {
			// An original hook can arrive before either startup pass. Complete
			// journal finalization before asking fleet restore to expose the card.
			b := &s.approvals
			b.Mu.Lock()
			ready := b.RecoveryDone
			b.Mu.Unlock()
			if ready {
				s.restoreInteractions(ctx)
			} else {
				s.recoverManagerApprovalJournals()
			}
			// Restoration may have taken the card past its original deadline or
			// observed a terminal row while finalizing the batch.
			waiting, err = s.retainDetachedWaiting(ctx, entry)
		}
		if err != nil {
			s.logf("defer restoring detached approval %s: %v", ix.ID, err)
			s.approvals.Mu.Lock()
			s.retryApprovalRecoveryLocked()
			s.approvals.Mu.Unlock()
		}
		if err != nil || waiting {
			if s.ownsDetachedWaiting(entry) {
				return detachedWaitingResolution(ix.ID), true, nil
			}
			return proto.Resolution{Dismiss: true, Pending: true, ApprovalID: ix.ID,
				Message: "The approval is being restored. The command has not executed. Wait for the owner’s decision."}, true, nil
		}
	}
	if err := s.checkRecordedInteractionOccurrence(ctx, ix); err != nil {
		return proto.Resolution{}, true, err
	}
	s.fleet.mu.Lock()
	p := s.fleet.interactions[ix.ID]
	local := p != nil && (p.local != nil || p.prepared != nil && !p.prepared.Terminal)
	s.fleet.mu.Unlock()
	if local {
		return proto.Resolution{}, false, nil
	}
	b := &s.approvals
	b.Mu.Lock()
	done := b.RecoveryDone
	if !done {
		// Recovery will release delivery after its complete batch is final. Until
		// then, finalizing this replay must not start a drain of its siblings.
		b.Recovering = true
	}
	b.Mu.Unlock()
	if !done {
		if err := s.finishRecoveredApproval(entry); err != nil {
			return proto.Resolution{}, true, err
		}
	}
	_, r, ended := s.outcome(ix.ID)
	if !ended {
		r = proto.Resolution{Reason: "assistant_restarted"}
	}
	r.Allow, r.Approve, r.Pending = nil, nil, false
	r.Dismiss, r.ApprovalID = true, ix.ID
	if entry.Continuation && entry.Status == "approved" {
		r.Reason = proto.ReasonDetachedApproved
	}
	return r, true, nil
}

// detachedOriginalReplay identifies the original resumable request whose card has
// a late grant or any recorded terminal outcome. The unused grant is enough
// while the outcome write is still in flight; history then prevents an Always
// rule from replacing the original Allow, Deny, expiry or failed outcome.
func (s *Service) detachedOriginalReplay(ctx context.Context, ix proto.Interaction) (bool, error) {
	if !ix.Resumable {
		return false, nil
	}
	unused, err := s.approvals.Detached.Has(ctx, s.store(), ix.ID)
	if err != nil {
		return false, err
	}
	if unused {
		return true, nil
	}
	_, journaled, err := s.approvalJournalRecord(ctx, ix)
	if err != nil {
		return false, err
	}
	if journaled {
		return true, nil
	}
	st := s.fleetStore()
	if st == nil {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	status, _, err := st.InteractionOutcome(ctx, ix.ID)
	if err != nil {
		return false, fmt.Errorf("read the original detached approval outcome: %w", err)
	}
	return status != "" && status != "pending", nil
}

// revokeDetachedGrant is the root adapter for the book's fail-closed revocation
// re-read; the journal occurrence match is the moved pure rule.
func (s *Service) revokeDetachedGrant(ctx context.Context, entry approvaldurable.JournalEntry) error {
	return s.approvals.Detached.Revoke(ctx, s.store(), entry.ID, func(fingerprint string, createdAt time.Time) bool {
		return approvaldurable.DetachedGrantMatchesJournal(fingerprint, createdAt, entry.Fingerprint, entry.UpdatedAt, entry.Status)
	})
}

// detachedContinuationPendingLocked is the root adapter for the book's
// continuation check; the caller holds the detached book lock across the handoff.
func (s *Service) detachedContinuationPendingLocked(ctx context.Context, id, digest string, cutoff time.Time) (bool, error) {
	return s.approvals.Detached.ContinuationPendingLocked(ctx, s.store(), id, digest, cutoff)
}

// A late release acknowledgement can arrive while the manager still has only
// the durable card. Read the journal only for a pending detachable command.
func (s *Service) detachedNodeEndAfterRelease(ctx context.Context, ix proto.Interaction) (bool, error) {
	if !ix.Detachable || !ix.Resumable {
		return false, nil
	}
	entry, found, err := s.approvalJournalRecord(ctx, ix)
	return found && entry.MatchesStored(ix) &&
		(entry.CanResumeDetached(ix) || entry.Status == "applying" || entry.Result != ""), err
}

// prepareRestoredDetached runs before the validated pending card is visible.
// Journaled commands use their retained deadline and late-decision path. Leave
// terminal and unreconstructable journal entries to the startup finalizer.
func (s *Service) prepareRestoredDetached(p *pending, stored proto.Interaction, entry approvaldurable.JournalEntry) bool {
	if !p.ix.Detachable || entry.ID == "" {
		return true
	}
	if !entry.MatchesStored(stored) {
		return true // another pending occurrence reused the runtime ID
	}
	if !p.ix.CreatedAt.Equal(stored.CreatedAt) || !entry.CanResumeDetached(stored) || !entry.WaitingUntil.After(time.Now()) {
		return false
	}
	p.ix.ExpiresAt = stored.ExpiresAt
	runCtx := s.runCtx()
	a := s.detachedApproval(runCtx, p.ix)
	a.Clarified, a.Waiting = true, true
	a.DecisionDeadline = p.ix.ExpiresAt
	close(a.Release)
	p.prepared = a
	a.DecisionTimer = time.AfterFunc(time.Until(a.DecisionDeadline), func() {
		if runCtx.Err() == nil {
			s.expirePreparedGen(p, 0)
		}
	})
	return true
}

func (s *Service) detachedApproval(ctx context.Context, ix proto.Interaction) *approvaldurable.Prepared {
	state := &approvaldurable.Prepared{Caller: ctx, Release: make(chan struct{}), Deliveries: map[string]approvaldurable.ClarifyDelivery{}}
	state.Op = approvalops.Operation{
		Denied:     "The owner denied this command. Nothing was executed. Do not retry it or create another approval for the same call.",
		Unanswered: "The approval ended without an owner Allow. Nothing was executed; do not retry unless the owner asks.",
		Apply: func(applyCtx context.Context, r proto.Resolution) (string, error) {
			s.fleet.mu.Lock()
			continued := state.Clarified
			s.fleet.mu.Unlock()
			if !continued {
				if r.Remembered {
					return "A newer Always allow covers this exact command through the original hook.", nil
				}
				return "The owner allowed this exact command through the original hook.", nil
			}
			if r.Remembered {
				// A newer explicit Always decision covers this sibling card. Its
				// late card must not mint another one-time grant or ask the model to
				// repeat a call that a later owner turn may already have run.
				state.ReportStatus = "covered"
				return "A newer Always allow covers this exact call. This older card executed nothing and requests no automatic retry; check whether the call already ran before making a later explicit call.", nil
			}
			if err := s.putDetachedGrant(applyCtx, ix, r); err != nil {
				return "", fmt.Errorf("%w: %v", approvalops.ErrNotApplied, err)
			}
			state.ReportStatus = "approved"
			return detachedContinuationText(ix, r), nil
		},
	}
	return state
}

// waitDetachedCard uses the prepared-approval coordinator for its first-answer-
// wins claim, clarification, durable result delivery and short initial wait.
// Apply creates a continuation grant only after the original caller was
// released. An immediate Allow returns through the original hook and leaves no
// unused second execution behind.
func (s *Service) waitDetachedCard(ctx context.Context, ix proto.Interaction) (proto.Resolution, error) {
	state := s.detachedApproval(ctx, ix)
	res, err := s.waitInteractionPrepared(ctx, ix, state)
	if errors.Is(err, errApprovalClarifying) {
		s.fleet.mu.Lock()
		waiting := state.Waiting
		s.fleet.mu.Unlock()
		if waiting {
			return detachedWaitingResolution(ix.ID), nil
		}
		text := approvalops.ClarifyingText
		return proto.Resolution{Dismiss: true, Pending: true, ApprovalID: ix.ID, Message: text}, nil
	}
	if err != nil {
		return proto.Resolution{}, err
	}
	if state.Err != nil {
		return proto.Resolution{}, state.Err
	}
	if res.ApprovalID != "" && res.Allow != nil && *res.Allow {
		// A detached Allow is a continuation fact, never an execution permit. The
		// only Allow for a late-approved call comes from consumeDetachedGrant.
		// This also closes a resumable interaction.create replay after its grant
		// was consumed; an immediate Allow has no ApprovalID and keeps the ordinary
		// resumable-hook behavior.
		r := proto.Resolution{Dismiss: true, ApprovalID: res.ApprovalID,
			Message: "The one-time continuation for this approval was already consumed or must be consumed by its exact retry; do not replay the original approval."}
		if !res.Remembered {
			r.Reason = proto.ReasonDetachedApproved
		}
		return r, nil
	}
	return res, nil
}

// detachedWaitingResolution and detachedContinuationText are the root forwarders
// of the approval wording rules in cardpolicy (#34788).
func detachedWaitingResolution(id string) proto.Resolution {
	return cardpolicy.WaitingResolution(id)
}

const detachedApprovalResultSummary = "Terminal"

// detachedContinuationText is the exact retry instruction. The approval journal
// adds display metadata at relay delivery, outside these model-facing words.
func detachedContinuationText(ix proto.Interaction, r proto.Resolution) string {
	return cardpolicy.DetachedContinuationText(ix, r)
}
