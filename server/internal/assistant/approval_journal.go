package assistant

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const approvalRestartCancelledText = prompts.ApprovalRestartCancelledText

var (
	// errApprovalConversationGone is the root name for the durable flow's sentinel;
	// the relay delivery and white-box tests name it here.
	errApprovalConversationGone = approvaldurable.ErrConversationGone
	// errApprovalExecutionUncertain distinguishes a durable interrupted/unknown
	// apply from an operation that is known not to have started. A restored owner
	// claim must never turn the former into a confident cancellation or run it again.
	// It is the durable approvals' own error (internal/assistant/approvaldurable), which their claim wraps.
	errApprovalExecutionUncertain = approvaldurable.ErrExecutionUncertain
)

// safeInteractionSummary is the root's one-line forwarder of the pure summary
// rule that moved to cardpolicy.SafeInteractionSummary (#34788).
func safeInteractionSummary(ix proto.Interaction) string {
	return cardpolicy.SafeInteractionSummary(ix)
}

// approvalResultText always names the literal interaction ID and says that the
// original card is no longer waiting, including when execution is uncertain.
// The wording rule lives in cardpolicy (#34788); this is the root forwarder.
func approvalResultText(id, status, text string) string {
	return cardpolicy.ApprovalResultText(id, status, text)
}

func approvalResultTextWithSummary(id, status, summary, text string) string {
	return cardpolicy.ApprovalResultTextWithSummary(id, status, summary, text)
}

func questionInvalidationResultText(id, summary string) string {
	return cardpolicy.QuestionInvalidationText(id, summary)
}

func recoveredTerminalJournalStatus(ix proto.Interaction, status string, resolution *proto.Resolution) string {
	return cardpolicy.RecoveredTerminalStatus(ix, status, resolution)
}

// shouldNotifyRestartInvalidated reports whether a non-resumable interaction
// cancelled by startup reconciliation needs a safe invalidation notice. It is
// the root forwarder of the cardpolicy rule (#34788).
func shouldNotifyRestartInvalidated(ix proto.Interaction) bool {
	return cardpolicy.RestartInvalidationNotified(ix)
}

// The journal book, its lock/flags and the delivery/recovery state machine live
// in approvaldurable.JournalFlow (approvaldurable/journal_flow.go, #34788). The
// *Service methods below are the root's thin entry points for the call sites and
// tests that name them; the fleet/relay/history side effects stay in the methods
// further down as the flow's JournalPort callbacks.

func (s *Service) findApprovalJournal(ctx context.Context, matches func(approvaldurable.JournalEntry) bool) (approvaldurable.JournalEntry, bool, error) {
	return s.approvals.Find(journalPort(s), ctx, matches)
}

func (s *Service) approvalJournalRecord(ctx context.Context, ix proto.Interaction) (approvaldurable.JournalEntry, bool, error) {
	return s.findApprovalJournal(ctx, func(a approvaldurable.JournalEntry) bool { return a.Matches(ix) })
}

func (s *Service) approvalJournalGrantRecord(ctx context.Context, id, fingerprint string, createdAt time.Time) (approvaldurable.JournalEntry, bool, error) {
	return s.approvals.GrantRecord(journalPort(s), ctx, id, fingerprint, createdAt)
}

func (s *Service) approvalJournalStarted(ctx context.Context, ix proto.Interaction) error {
	return s.startApprovalJournal(ctx, ix, time.Time{})
}

func (s *Service) startApprovalJournal(ctx context.Context, ix proto.Interaction, waitingUntil time.Time) error {
	return s.approvals.Start(journalPort(s), ctx, ix, waitingUntil)
}

// approvalJournalApplying is persisted immediately before the retained
// operation executes. A restart in this state has an uncertain outcome, never a
// fabricated cancellation or success.
func (s *Service) approvalJournalApplying(ctx context.Context, ix proto.Interaction) error {
	return s.approvals.Applying(journalPort(s), ctx, ix)
}

func (s *Service) approvalJournalAborted(ctx context.Context, ix proto.Interaction) {
	s.approvals.Aborted(journalPort(s), ctx, ix)
}

func (s *Service) approvalJournalFinished(ctx context.Context, ix proto.Interaction, status, text string, finalized bool) approvaldurable.JournalEntry {
	return s.approvals.Finished(journalPort(s), ctx, ix, status, text, finalized)
}

func (s *Service) retireApprovalJournalResult(ctx context.Context, a approvaldurable.JournalEntry) {
	s.approvals.RetireResult(journalPort(s), ctx, a)
}

func (s *Service) currentApprovalJournalEntry(ctx context.Context, entry approvaldurable.JournalEntry) (approvaldurable.JournalEntry, bool, error) {
	return s.approvals.Current(journalPort(s), ctx, entry)
}

func (s *Service) approvalJournalFinalized(ctx context.Context, entry approvaldurable.JournalEntry) error {
	return s.approvals.Finalized(journalPort(s), ctx, entry)
}

// adoptRecoveredTerminal reconciles a stale restart-delivery entry with the
// terminal outcome already durable for the same occurrence. The caller holds
// fleet.mu and has no matching live claimed card, so a live finalizer cannot be
// between its history and journal writes. In particular an owner Allow keeps
// its continuation grant instead of being revoked as a restart cancellation.
func (s *Service) adoptRecoveredTerminal(ctx context.Context, entry approvaldurable.JournalEntry, ix proto.Interaction, status string, resolution *proto.Resolution) (approvaldurable.JournalEntry, error) {
	return s.approvals.AdoptRecoveredTerminal(journalPort(s), ctx, entry, ix, status, resolution)
}

func (s *Service) deliverApprovalResults() {
	s.approvals.DeliverResults(journalPort(s))
}

// retryApprovalRecoveryLocked re-arms recovery after a failed read/finalize. The
// caller holds s.approvals.Mu, as the original root book lock did.
func (s *Service) retryApprovalRecoveryLocked() {
	s.approvals.RetryRecoveryLocked(journalPort(s))
}

// Startup and a reconnect can both start this batch. Give it its own manager
// deadline independent of the hook and of preceding scheduler recovery work.
func (s *Service) recoverManagerApprovalJournals() {
	ctx, cancel := context.WithTimeout(s.runCtx(), taskFailTimeout)
	defer cancel()
	s.recoverApprovalJournals(ctx)
}

func (s *Service) recoverApprovalJournals(ctx context.Context) {
	s.approvals.Recover(journalPort(s), ctx)
}

func (s *Service) recordRestartInvalidation(ctx context.Context, ix proto.Interaction) {
	s.approvals.RecordRestartInvalidation(journalPort(s), ctx, ix)
}

// deliverApprovalResult hands one finalized entry to the exact conversation or
// its durable relay queue, within ctx and the writer lease fence: once the fence
// ended it neither sends nor queues. This is the JournalPort.DeliverResult
// callback; the conversation/relay mechanics stay in the root.
func (s *Service) deliverApprovalResult(ctx context.Context, a approvaldurable.JournalEntry) error {
	ctx, unfence := s.writerLease.Bind(ctx)
	defer unfence()
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	if a.Continuation {
		// Serialize with grant consumption through the actual conversation/queue
		// handoff. If another call consumed first, the late result must not tell
		// the model to execute that same call again (especially under Always).
		s.approvals.Detached.Lock()
		defer s.approvals.Detached.Unlock()
		// An inline consumer can retire the result after the drain took its snapshot.
		if _, found, err := s.findApprovalJournal(ctx, a.SameResult); err != nil || !found {
			return err
		}
		pending, err := s.detachedContinuationPendingLocked(ctx, a.ID, a.Fingerprint, a.UpdatedAt)
		if err != nil {
			return fmt.Errorf("check detached continuation before delivery: %w", err)
		}
		if !pending {
			a.Result = approvaldurable.ConsumedContinuationText(a.ID)
			a.Status = "consumed"
		}
	}
	if _, deleted, err := s.deletedConversation(ctx, a.MachineID, a.SessionID); err != nil {
		return fmt.Errorf("check the originating conversation's deletion record: %w", err)
	} else if deleted {
		return errApprovalConversationGone
	}
	var res struct {
		OK bool `json:"ok"`
	}
	if err := s.call(ctx, a.MachineID, DeviceSessionGet, map[string]any{"session_id": a.SessionID}, &res); err != nil {
		return err
	}
	if !res.OK {
		// session.get reads the manager's current cache. A restart, an offline
		// node, or a list that has not arrived yet says nothing about deletion.
		return errors.New("the originating conversation is not currently listed")
	}
	title := "Approval result"
	if a.Kind == proto.IxQuestion {
		title = "Question result"
	}
	msg := relayMsg{From: approvalResultFrom + a.ID, FromTitle: title, Tool: askAnswerTool,
		Text: a.Result, ApprovalResultMarker: a.ResultMarker(), At: a.UpdatedAt, Private: a.Private,
		Continuation: a.Continuation, ContinuationDigest: a.Fingerprint}
	if msg.At.IsZero() {
		msg.At = time.Now().UTC()
	}
	if msg.Continuation && msg.OnceID == "" {
		msg.OnceID = relayMsgID(a.SessionID, msg)
	}
	working, placeholder := false, false
	if c, ok := s.session(ctx, a.MachineID, a.SessionID); ok {
		working = c.Status == proto.StatusWorking || c.Starting || (a.Continuation && c.Status == proto.StatusBlocked)
		placeholder = c.LogicalPlaceholder || (c.Assistant && c.Cwd == "" && c.Space == "" && s.logicalHistory().IsLogicalOfflineRow(c))
	}
	if !working {
		if err := s.tryDirectRelay(ctx, a.MachineID, a.SessionID, &msg); err == nil {
			return nil
		} else if lost := context.Cause(ctx); errors.Is(lost, db.ErrWriterLeaseLost) {
			return lost // the fence refused it: the journal keeps it for the next pass or manager, nothing is queued
		} else if s.refusedDirect(ctx, a.MachineID, a.SessionID, msg, err) {
			return nil // a runtime conversation that cannot take it: the owner was pushed (relayRefused)
		} else if !placeholder && relayFailureOf(err) == relayFailedGone {
			return errApprovalConversationGone
		} else if !relayInDoubt(err) && !refusedForGood(err) {
			// A transient send refusal may still be retried through the durable
			// queue; an actually missing conversation was rejected above.
			s.logf("approval result %s direct send: %v; queued", a.ID, err)
		}
	}
	if lost := context.Cause(ctx); errors.Is(lost, db.ErrWriterLeaseLost) {
		return lost
	}
	return s.queueApprovalResult(a.MachineID, a.SessionID, msg)
}

// tryQueuedApprovalRelay rechecks a detached continuation at the last possible
// boundary. Grant consumption stays excluded through the actual send, including
// when an Always rule would let the requested retry execute without a prompt.
func (s *Service) tryQueuedApprovalRelay(ctx context.Context, machine, to string, original *relayMsg) (relayMsg, time.Duration, error) {
	if !original.Continuation {
		return s.tryQueuedRelay(ctx, machine, to, original)
	}
	msg := *original
	s.approvals.Detached.Lock()
	defer s.approvals.Detached.Unlock()
	id := strings.TrimPrefix(msg.From, approvalResultFrom)
	pending, err := s.detachedContinuationPendingLocked(ctx, id, msg.ContinuationDigest, msg.At)
	if err != nil {
		return msg, time.Minute, fmt.Errorf("recheck queued detached continuation: %w", err)
	}
	if !pending {
		msg.Text = approvaldurable.ConsumedContinuationText(id)
		msg.ApprovalResultMarker = prompts.ApprovalResultMarker(id, "consumed", "approval", detachedApprovalResultSummary)
	}
	return s.tryQueuedRelayText(ctx, machine, to, original, msg)
}

// retireInlineApprovalResult holds the detached grant book lock through both removals. The
// journal and relay locks are acquired separately. A drain that already read
// the queued head checks that head again under relays.mu before sending it.
// matchesContinuation tests a queued relay message against the consumed grant.
func (s *Service) retireInlineApprovalResult(ctx context.Context, to, id string, matchesContinuation func(digest string, cutoff time.Time) bool, a approvaldurable.JournalEntry) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), historyTimeout)
	defer cancel()
	if a.ID != "" {
		s.retireApprovalJournalResult(ctx, a)
	}
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(ctx) {
		return
	}
	q := b.st.Queue[to]
	kept := slices.DeleteFunc(q, func(m relayMsg) bool {
		return m.Continuation && m.From == approvalResultFrom+id && matchesContinuation(m.ContinuationDigest, m.At)
	})
	if len(kept) == len(q) {
		return
	}
	b.st.Queue[to] = kept
	if len(kept) == 0 {
		delete(b.st.Queue, to)
	}
	s.saveRelayBestEffortLocked()
}

// queueApprovalResult deduplicates by the stable once_id before persisting.
func (s *Service) queueApprovalResult(machine, to string, msg relayMsg) error {
	if msg.Continuation && msg.OnceID == "" {
		msg.OnceID = relayMsgID(to, msg)
	}
	b := &s.relays
	b.mu.Lock()
	if !s.relayLocked(context.Background()) {
		b.mu.Unlock()
		return errors.New("the relay queue is unavailable")
	}
	id := relayMsgID(to, msg)
	for _, old := range b.st.Queue[to] {
		if relayMsgID(to, old) == id || sameLegacyContinuationRelay(old, msg) {
			b.mu.Unlock()
			return nil
		}
	}
	msg.QueuedAt, msg.Depth = time.Now().UTC(), len(b.st.Queue[to])+1
	b.st.Queue[to] = append(b.st.Queue[to], msg)
	if err := s.saveRelayLocked(); err != nil {
		// The journal still owns this result. Do not acknowledge an in-memory-only
		// queue entry that a restart could lose; let the durable journal retry it.
		q := b.st.Queue[to]
		if len(q) == 1 {
			delete(b.st.Queue, to)
		} else {
			b.st.Queue[to] = q[:len(q)-1]
		}
		b.mu.Unlock()
		return fmt.Errorf("persist approval result relay: %w", err)
	}
	b.mu.Unlock()
	if c, ok := s.session(context.Background(), machine, to); ok {
		s.drainRelays(machine, []proto.Session{c})
	}
	return nil
}

// retainDetachedWaiting is the JournalPort.RetainDetachedWaiting callback. It
// classifies a detached candidate against the interaction record and the live fleet.
func (s *Service) retainDetachedWaiting(ctx context.Context, entry approvaldurable.JournalEntry) (bool, error) {
	if s.ownsDetachedWaiting(entry) {
		return true, nil
	}
	recorder, ok := s.store().(interactionRecorder)
	if !ok {
		return false, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, historyTimeout)
	defer cancel()
	rec, err := recorder.InteractionRecord(readCtx, entry.ID)
	if err != nil {
		return false, err
	}
	if rec != nil && rec.Status == "pending" && entry.CanResumeDetached(rec.Interaction) && entry.WaitingUntil.After(time.Now()) {
		return true, nil
	}
	// A reconnect can install the card and claim a timely Allow during the read.
	return s.ownsDetachedWaiting(entry), nil
}

func (s *Service) ownsDetachedWaiting(entry approvaldurable.JournalEntry) bool {
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	p := s.fleet.interactions[entry.ID]
	return p != nil && p.prepared != nil && p.prepared.Waiting && entry.MatchesStored(p.ix)
}

// finishRecoveredApproval closes only the journal's occurrence. A different
// live occurrence is never claimed. With no matching live card, the fleet mutex
// stays held through the strict database write so restoreInteractions cannot
// validate a pending snapshot and then reinstall it after recovery closes it.
// A live owner claim wins over restart-generated delivery text; recovery then
// retries after that claim's honest outcome is durable instead of writing a
// competing cancellation or blocking the complete delivery batch forever.
func (s *Service) finishRecoveredApproval(entry approvaldurable.JournalEntry) error {
	current, found, err := s.currentApprovalJournalEntry(context.Background(), entry)
	if err != nil || !found {
		return err
	}
	if current.Finalized {
		return nil
	}
	entry = current
	id := entry.ID
	historyStatus, journalStatus, text, restartCancelled := approvaldurable.RecoveredOutcome(entry)
	r := proto.Resolution{Dismiss: true, Reason: "assistant_restarted"}
	if journalStatus == "denied" {
		allow := false
		r = proto.Resolution{Allow: &allow, Reason: "assistant_restarted"}
	}
	if historyStatus == "expired" {
		// Match live finishPrepared expiry semantics. Persisting the synthetic
		// restart dismissal here would replay an expired card as merely dismissed.
		r = proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired}
	}
	by := endedByOf(historyStatus, &r)
	if restartCancelled {
		by = db.EndedByCleared
	}
	s.fleet.mu.Lock()
	p := s.fleet.interactions[id]
	if p != nil && !entry.MatchesStored(p.ix) {
		p = nil
	}
	if p == nil {
		candidate := entry.JournalInteraction()
		if recorder, ok := s.store().(interactionRecorder); ok {
			readCtx, cancel := context.WithTimeout(context.Background(), historyTimeout)
			rec, readErr := recorder.InteractionRecord(readCtx, entry.ID)
			cancel()
			if readErr != nil {
				s.fleet.mu.Unlock()
				return readErr
			}
			if rec != nil && entry.MatchesStored(rec.Interaction) {
				// Use the complete stored call when it is the same occurrence. A
				// tombstone deliberately has no tool arguments and must not be
				// mistaken for a different fingerprint.
				candidate = rec.Interaction
				if rec.Status != "pending" {
					matches := rec.Status == historyStatus
					if rec.Status == "resolved" {
						matches = recoveredTerminalJournalStatus(rec.Interaction, rec.Status, rec.Resolution) == journalStatus
					}
					if !matches && !(journalStatus == "failed" && rec.Status == "cancelled") {
						entry, err = s.adoptRecoveredTerminal(context.Background(), entry, rec.Interaction, rec.Status, rec.Resolution)
						if err != nil {
							s.fleet.mu.Unlock()
							return err
						}
					}
					s.fleet.mu.Unlock()
					return s.approvalJournalFinalized(context.Background(), entry)
				}
			}
		}
		err := s.recordEndOccurrenceStrictBy(candidate, historyStatus, by, &r)
		s.fleet.mu.Unlock()
		if err != nil {
			return err
		}
		return s.approvalJournalFinalized(context.Background(), entry)
	}
	s.fleet.mu.Unlock()
	s.fleet.mu.Lock()
	if s.fleet.interactions[id] != p {
		s.fleet.mu.Unlock()
		return fmt.Errorf("interaction %s changed occurrence during recovery", id)
	}
	if p.claimed {
		s.fleet.mu.Unlock()
		return fmt.Errorf("interaction %s has an owner claim still finalizing", id)
	}
	if p.prepared != nil {
		s.fleet.mu.Unlock()
		if !s.endPreparedIfBy(p, historyStatus, "", text, nil, by) {
			return fmt.Errorf("interaction %s has an owner claim still finalizing", id)
		}
	} else {
		a := &approvaldurable.Prepared{Terminal: true, Clarified: true, Result: r,
			Outcome: approvalops.Outcome{Text: text}, ReportStatus: journalStatus, FinalStatus: historyStatus}
		p.prepared, p.claimed, p.resolution = a, true, &r
		p.endedBy = by
		p.expired = historyStatus == "expired"
		if p.resolved == nil {
			p.resolved = make(chan struct{})
		}
		s.fleet.mu.Unlock()
		_ = s.finishPrepared(p, historyStatus)
	}
	if err := s.recordEndOccurrenceStrictBy(p.ix, historyStatus, by, &r); err != nil {
		return err
	}
	return s.approvalJournalFinalized(context.Background(), entry)
}
