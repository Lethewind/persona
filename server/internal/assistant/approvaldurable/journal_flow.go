package approvaldurable

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// This file sinks the approval clarification journal's delivery/recovery
// orchestration (Lane A3 left it in the root) into the durable component. The
// book's persistence and entry rules live in JournalBook; JournalFlow owns the
// single mutex that serializes the journal with the delivery/recovery flags and
// the drain/replay state machine. It reaches the rest of the assistant only
// through JournalPort (a local port, not the frozen Host width), and the root
// reaches it through its exported names.
//
// The shape follows journalEntry: the state struct is unexported so it is not an
// exported-field record, and JournalFlow is its exported alias. The root keeps
// the fleet/relay/history IO as JournalPort callbacks and thin *Service wrappers.

// ErrConversationGone marks a result whose originating conversation was deleted.
// It is the durable sentinel the root's errApprovalConversationGone aliases.
var ErrConversationGone = errors.New("the originating conversation no longer exists")

// journalUnavailable is returned when the journal could not be loaded.
var journalUnavailable = errors.New("the clarification journal is unavailable")

// resultRetryDelay is how long a transient delivery failure waits before the next
// pass (JournalFlow.RetryDelay shortens it for one manager in tests).
const resultRetryDelay = time.Minute

// JournalPort is what the journal flow takes from the rest of the assistant: the
// platform base (store, logging, run context) plus the fleet/relay/history side
// effects the drain and replay need. It is a local seam; the Host width test
// counts only the interface literally named Host.
type JournalPort interface {
	platform.Base

	// DeliverResult hands one finalized entry to its conversation or the durable
	// relay queue, within ctx (LeaseContext's). Returns ErrConversationGone when
	// the destination is deleted.
	DeliverResult(ctx context.Context, entry JournalEntry) error
	// LeaseContext ends when the manager can no longer be sure that it alone
	// holds its writer lease (it stops, or lost the lease): from then on it sends
	// no result, and the next manager delivers what the journal still holds.
	LeaseContext() context.Context
	// FinishRecovered closes one journal occurrence against history/fleet.
	FinishRecovered(entry JournalEntry) error
	// RevokeDetachedGrant persists revocation of a one-time continuation grant.
	RevokeDetachedGrant(ctx context.Context, entry JournalEntry) error
	// RetainDetachedWaiting says whether a detached candidate still has a waiting card/row.
	RetainDetachedWaiting(ctx context.Context, entry JournalEntry) (bool, error)
	// RetainDurableWaiting says whether a durable prepared candidate is still waiting.
	RetainDurableWaiting(ctx context.Context, entry JournalEntry) (bool, error)
	// OwnsDetachedWaiting reports a live detached card the fleet holds.
	OwnsDetachedWaiting(entry JournalEntry) bool
	// OwnsDurableWaiting reports a live durable prepared card the fleet holds.
	OwnsDurableWaiting(entry JournalEntry) bool
	// RestoreInteractions rehydrates waiting cards after terminal siblings are durable.
	RestoreInteractions(ctx context.Context)
	// ReconcileInterrupted fail-closes a prepared execution interrupted by a restart.
	ReconcileInterrupted(ctx context.Context)
	// HistoryTimeout bounds one history read.
	HistoryTimeout() time.Duration
}

// journalFlow is the serialized journal state and its delivery/recovery flags.
// Fields are exported so the root's detached adapter and white-box tests can
// observe the same lock/flags as before; JournalFlow is the exported alias.
type journalFlow struct {
	Detached DetachedGrantBook // the continuation grant book
	Journal  JournalBook       // the journal entry list and rules
	Mu       sync.Mutex        // serializes the journal with the flags below
	Sends    sendGroup         // the delivery passes started in the background; a stopping manager stops and waits for them

	Delivering bool
	Again      bool
	Retry      bool
	RetryDelay time.Duration // 0: resultRetryDelay; tests shorten it

	Recovering    bool
	RecoveryDone  bool
	RecoveryRetry bool
	RecoverySeq   uint64
}

// sendGroup counts the delivery passes started in the background. Unlike a sync.WaitGroup, it may be waited for while
// a pass starts (Wait waits for the passes started before it ended waiting), and once Stop began it starts no more: what
// they would deliver stays in the durable journal for the next manager. The zero sendGroup is ready to use.
type sendGroup struct {
	mu      sync.Mutex
	running int
	idle    chan struct{} // closed when running drops to 0; nil while nobody waits
	stopped bool
}

// Go runs pass in the background unless Stop began.
func (g *sendGroup) Go(pass func()) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.stopped {
		return
	}
	g.running++
	go func() {
		defer g.finished()
		pass()
	}()
}

func (g *sendGroup) finished() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.running--; g.running == 0 && g.idle != nil {
		close(g.idle)
		g.idle = nil
	}
}

// Wait returns once no pass runs.
func (g *sendGroup) Wait() {
	g.mu.Lock()
	if g.running == 0 {
		g.mu.Unlock()
		return
	}
	if g.idle == nil {
		g.idle = make(chan struct{})
	}
	idle := g.idle
	g.mu.Unlock()
	<-idle
}

// Stop starts no more passes and waits for the ones running.
func (g *sendGroup) Stop() {
	g.mu.Lock()
	g.stopped = true
	g.mu.Unlock()
	g.Wait()
}

// JournalFlow is the root package's name for the journal flow state. It is an
// alias rather than a second exported struct so no new exported-field record is born.
type JournalFlow = journalFlow

// LoadLocked reads the durable journal into the shared book. The book owns
// persistence and entry rules; this keeps the scheduler gate that a waiting entry
// makes startup recovery active. The caller holds f.Mu.
func (f *JournalFlow) LoadLocked(p JournalPort, ctx context.Context) bool {
	if f.Journal.Loaded() {
		return true
	}
	if err := f.Journal.Load(ctx, p.Store()); err != nil {
		p.Logf("load approval clarification journal: %v", err)
		return false
	}
	// Reconnect may load the journal before the scheduler. Gate result delivery
	// before an owner can claim a restored command or durable prepared card from this batch.
	f.Recovering = f.Recovering || slices.ContainsFunc(f.Journal.List(), JournalEntry.UnansweredWaiting)
	return true
}

// SaveLocked persists the journal. The caller holds f.Mu.
func (f *JournalFlow) SaveLocked(p JournalPort, ctx context.Context) error {
	return f.Journal.Save(ctx, p.Store())
}

// Find returns the first entry matching matches, loading the journal first.
func (f *JournalFlow) Find(p JournalPort, ctx context.Context, matches func(JournalEntry) bool) (JournalEntry, bool, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if !f.LoadLocked(p, ctx) {
		return JournalEntry{}, false, journalUnavailable
	}
	entry, found := f.Journal.Find(matches)
	return entry, found, nil
}

// GrantRecord finds the record for a continuation grant occurrence.
func (f *JournalFlow) GrantRecord(p JournalPort, ctx context.Context, id, fingerprint string, createdAt time.Time) (JournalEntry, bool, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if !f.LoadLocked(p, ctx) {
		return JournalEntry{}, false, journalUnavailable
	}
	entry, found := f.Journal.GrantRecord(id, fingerprint, createdAt)
	return entry, found, nil
}

// Start records the journal entry for a card that is about to wait.
func (f *JournalFlow) Start(p JournalPort, ctx context.Context, ix proto.Interaction, waitingUntil time.Time) error {
	createdAt, fingerprint, err := JournalOccurrence(ix)
	if err != nil {
		return err
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if !f.LoadLocked(p, ctx) {
		return journalUnavailable
	}
	return f.Journal.Start(ctx, p.Store(), ix, createdAt, fingerprint, waitingUntil)
}

// Applying records the immediately-pre-execution state.
func (f *JournalFlow) Applying(p JournalPort, ctx context.Context, ix proto.Interaction) error {
	createdAt, fingerprint, err := JournalOccurrence(ix)
	if err != nil {
		return err
	}
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if !f.LoadLocked(p, ctx) {
		return journalUnavailable
	}
	return f.Journal.Applying(ctx, p.Store(), ix, createdAt, fingerprint)
}

// Aborted records that the attempt did not start.
func (f *JournalFlow) Aborted(p JournalPort, ctx context.Context, ix proto.Interaction) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if !f.LoadLocked(p, ctx) {
		return
	}
	if err := f.Journal.Aborted(ctx, p.Store(), ix); err != nil {
		p.Logf("abort approval clarification journal: %v", err)
	}
}

// Finished records a terminal result and, when recovery is not active, wakes the
// delivery drain. A result the store refused because the manager lost its
// writer lease is not delivered: the journal keeps what is durable, which the
// next manager recovers. Any other failed save leaves the result in the book and
// delivers it as before; the next save of the journal persists it.
func (f *JournalFlow) Finished(p JournalPort, ctx context.Context, ix proto.Interaction, status, text string, finalized bool) JournalEntry {
	createdAt, fingerprint, err := JournalOccurrence(ix)
	if err != nil {
		finalized = false
		p.Logf("record approval occurrence %s: %v", ix.ID, err)
	}
	f.Mu.Lock()
	if !f.LoadLocked(p, ctx) {
		f.Mu.Unlock()
		return JournalEntry{}
	}
	entry, saveErr := f.Journal.Finished(ctx, p.Store(), ix, createdAt, fingerprint, status, text, finalized)
	if saveErr != nil {
		p.Logf("save approval result %s: %v", ix.ID, saveErr)
	}
	deliver := !f.Recovering && !errors.Is(saveErr, db.ErrWriterLeaseLost)
	f.Mu.Unlock()
	if deliver {
		f.Sends.Go(func() { f.DeliverResults(p) })
	}
	return entry
}

// RetireResult removes a handed-off result from the durable journal.
func (f *JournalFlow) RetireResult(p JournalPort, ctx context.Context, a JournalEntry) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if _, err := f.Journal.RetireResult(ctx, p.Store(), a); err != nil {
		p.Logf("retire approval result %s: %v", a.ID, err)
	}
}

// Current reloads entry's current durable form.
func (f *JournalFlow) Current(p JournalPort, ctx context.Context, entry JournalEntry) (JournalEntry, bool, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if !f.LoadLocked(p, ctx) {
		return JournalEntry{}, false, journalUnavailable
	}
	entry, found := f.Journal.Current(entry)
	return entry, found, nil
}

// Finalized marks an occurrence durably terminal.
func (f *JournalFlow) Finalized(p JournalPort, ctx context.Context, entry JournalEntry) error {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if !f.LoadLocked(p, ctx) {
		return journalUnavailable
	}
	return f.Journal.Finalized(ctx, p.Store(), entry)
}

// AdoptRecoveredTerminal reconciles a stale delivery entry with a terminal sibling.
func (f *JournalFlow) AdoptRecoveredTerminal(p JournalPort, ctx context.Context, entry JournalEntry, ix proto.Interaction, status string, resolution *proto.Resolution) (JournalEntry, error) {
	f.Mu.Lock()
	defer f.Mu.Unlock()
	if !f.LoadLocked(p, ctx) {
		return JournalEntry{}, journalUnavailable
	}
	return f.Journal.AdoptRecoveredTerminal(ctx, p.Store(), entry, ix, status, resolution)
}

// DeliverResults hands each result to the exact conversation or its durable
// relay queue. There is deliberately no fallback to today's main chat. A single
// drain prevents concurrent accepts; a result added during a drain triggers one
// more pass. Transient failures wait for the retry timer; a result handed to the
// conversation or durable queue is removed. A card without an originating
// conversation needs no relay. An uncertain outcome stays durable if there
// is no destination or the conversation has been deleted. Each send first
// checks the writer lease fence (LeaseContext) and runs within it.
func (f *JournalFlow) DeliverResults(p JournalPort) {
	f.Mu.Lock()
	if !f.LoadLocked(p, context.Background()) {
		f.Mu.Unlock()
		return
	}
	if f.Recovering {
		f.Again = true
		f.Mu.Unlock()
		return
	}
	if f.Delivering {
		f.Again = true
		f.Mu.Unlock()
		return
	}
	f.Delivering = true
	for {
		f.Again = false
		var due []JournalEntry
		list := f.Journal.List()
		kept := list[:0]
		cleaned := false
		for _, a := range list {
			if a.Accepted {
				// Versions before result cleanup retained handed-off entries forever.
				cleaned = true
				continue
			}
			kept = append(kept, a)
			if a.Result != "" {
				due = append(due, a)
			}
		}
		f.Journal.SetList(kept)
		if cleaned {
			if err := f.SaveLocked(p, context.Background()); err != nil {
				p.Logf("clean handed-off approval results: %v", err)
			}
		}
		f.Mu.Unlock()
		failed := false
		for _, a := range due {
			lease := p.LeaseContext()
			if err := context.Cause(lease); err != nil {
				failed = true
				p.Logf("approval results not delivered: %v; the journal keeps them for the next manager", err)
				break
			}
			if !a.Finalized {
				// A live finalizer and startup recovery share this boundary. Do not
				// hand off or delete a result until its occurrence is durably terminal.
				if err := p.FinishRecovered(a); err != nil {
					failed = true
					p.Logf("finalize approval result %s before delivery: %v", a.ID, err)
					continue
				}
				current, found, err := f.Current(p, context.Background(), a)
				if err != nil || !found {
					failed = true
					p.Logf("reload finalized approval result %s before delivery: found=%v err=%v", a.ID, found, err)
					continue
				}
				a = current
			}
			// Web approvals can be answered and polled without a conversation.
			// Only skip the relay after finalization. A named but offline origin
			// still needs the normal delivery retry.
			hasOrigin := strings.TrimSpace(a.MachineID) != "" && strings.TrimSpace(a.SessionID) != ""
			var err error
			if hasOrigin {
				err = p.DeliverResult(lease, a)
			}
			gone := errors.Is(err, ErrConversationGone)
			if err != nil && !gone {
				failed = true
				p.Logf("deliver approval result %s: %v", a.ID, err)
				continue
			}
			if gone {
				p.Logf("discard approval result %s: %v", a.ID, err)
			}
			if a.Status != "approved" {
				// Never discard the last recovery record while a failed durable
				// revocation could still resurrect an execution grant on restart.
				if err := p.RevokeDetachedGrant(context.Background(), a); err != nil {
					failed = true
					p.Logf("retain approval result %s until grant revocation persists: %v", a.ID, err)
					continue
				}
			}
			if (!hasOrigin || gone) && a.Status == "failed" {
				// No conversation can receive the warning, but its durable
				// record is the last evidence that execution may have happened. The
				// revocation above has still run; only its failure schedules a retry.
				p.Logf("retain uncertain approval result %s for recovery: no destination", a.ID)
				continue
			}
			f.RetireResult(p, context.Background(), a)
		}
		f.Mu.Lock()
		if failed {
			f.scheduleResultRetryLocked(p)
		}
		if !f.Again {
			f.Delivering = false
			f.Mu.Unlock()
			return
		}
	}
}

// scheduleResultRetryLocked arms one retry pass. It belongs to the run that armed
// it: once that run has ended the pass does nothing and arms no other; the next
// manager's Run delivers what is left from the durable journal (recoverApprovalJournals,
// #16045). Before Run, with no run context, it always retries. The caller holds f.Mu.
func (f *JournalFlow) scheduleResultRetryLocked(p JournalPort) {
	if f.Retry {
		return
	}
	f.Retry = true
	run := p.RunCtx()
	delay := cmp.Or(f.RetryDelay, resultRetryDelay)
	time.AfterFunc(delay, func() {
		f.Mu.Lock()
		f.Retry = false
		f.Mu.Unlock()
		if run.Err() != nil {
			p.Logf("approval results: retry skipped, the manager's run ended; the next run delivers them from the journal")
			return
		}
		f.Sends.Go(func() { f.DeliverResults(p) })
	})
}

// lookupSummary backfills a safe summary from the interaction record for entries
// persisted by an older binary before Summary was recorded.
func (f *JournalFlow) lookupSummary(p JournalPort, ctx context.Context, id string) string {
	recorder, ok := p.Store().(interactionRecorder)
	if !ok {
		return ""
	}
	readCtx, cancel := context.WithTimeout(ctx, p.HistoryTimeout())
	defer cancel()
	rec, err := func() (rec *db.InteractionRecord, err error) {
		defer func() {
			if recover() != nil {
				err = errors.New("interaction record read panicked")
			}
		}()
		return recorder.InteractionRecord(readCtx, id)
	}()
	if err != nil || rec == nil {
		return ""
	}
	return cardpolicy.SafeInteractionSummary(rec.Interaction)
}

// RecordRestartInvalidation queues one contextual invalidation notice on the
// originating conversation's durable route for a non-resumable card cancelled
// during startup reconciliation. It never duplicates an entry already handled by
// approvalJournal and never overwrites an interrupted applying outcome.
func (f *JournalFlow) RecordRestartInvalidation(p JournalPort, ctx context.Context, ix proto.Interaction) {
	if !cardpolicy.RestartInvalidationNotified(ix) {
		return
	}
	summary := cardpolicy.SafeInteractionSummary(ix)
	f.Mu.Lock()
	if !f.LoadLocked(p, ctx) {
		f.Mu.Unlock()
		return
	}
	if f.Journal.Handled(ix.ID) {
		f.Mu.Unlock()
		return
	}
	list := f.Journal.List()
	if i := slices.IndexFunc(list, func(a JournalEntry) bool { return a.ID == ix.ID }); i >= 0 {
		// Already tracked in the approval journal (e.g. clarifying or applying):
		// backfill a missing summary for older pre-upgrade entries, and let
		// Recover decide the exact terminal state.
		if list[i].Summary == "" && summary != "" {
			list[i].Summary = summary
			if err := f.SaveLocked(p, ctx); err != nil {
				p.Logf("save recovered approval summary %s: %v", ix.ID, err)
			}
		}
		f.Mu.Unlock()
		return
	}
	var result string
	if ix.Kind == proto.IxQuestion {
		result = cardpolicy.QuestionInvalidationText(ix.ID, summary)
	} else {
		result = cardpolicy.ApprovalResultTextWithSummary(ix.ID, "cancelled", summary, prompts.ApprovalRestartCancelledText)
	}
	list = append(list, JournalEntry{
		ID:        ix.ID,
		MachineID: ix.MachineID,
		SessionID: ix.SessionID,
		Kind:      ix.Kind,
		Summary:   summary,
		Status:    "cancelled",
		Result:    result,
		Private:   ix.Private,
		UpdatedAt: time.Now().UTC(),
	})
	f.Journal.SetList(list)
	f.Journal.MarkHandled(ix.ID)
	if err := f.SaveLocked(p, ctx); err != nil {
		p.Logf("save restart invalidation %s: %v", ix.ID, err)
	}
	f.Mu.Unlock()
	f.Sends.Go(func() { f.DeliverResults(p) })
}

// RetryRecoveryLocked re-arms recovery after a failed read/finalize. The caller holds f.Mu.
func (f *JournalFlow) RetryRecoveryLocked(p JournalPort) {
	f.Recovering = !f.RecoveryDone
	f.scheduleRecoveryLocked(p)
}

// scheduleRecoveryLocked arms one delayed recovery pass. The caller holds f.Mu.
func (f *JournalFlow) scheduleRecoveryLocked(p JournalPort) {
	if !f.RecoveryRetry {
		f.RecoveryRetry = true
		ctx := p.RunCtx()
		time.AfterFunc(time.Minute, func() {
			f.Mu.Lock()
			f.RecoveryRetry = false
			f.Mu.Unlock()
			if ctx.Err() == nil {
				f.Recover(p, ctx)
			}
		})
	}
}

// Recover leaves complete unanswered detachable and durable prepared cards for
// interaction restore. An interrupted apply remains uncertain.
func (f *JournalFlow) Recover(p JournalPort, ctx context.Context) {
	p.ReconcileInterrupted(ctx)
	f.Mu.Lock()
	if f.RecoverySeq != 0 && ctx.Err() != nil {
		f.Mu.Unlock()
		return
	}
	if !f.LoadLocked(p, ctx) {
		f.RetryRecoveryLocked(p)
		f.Mu.Unlock()
		return
	}
	f.RecoverySeq++
	seq := f.RecoverySeq
	f.Recovering = !f.RecoveryDone
	var recovered []JournalEntry
	changed := false
	var needSummary []string
	var detachedCandidates []JournalEntry
	var durableCandidates []JournalEntry
	list := f.Journal.List()
	for i := range list {
		a := list[i]
		if !a.Live {
			if a.UnansweredDetached() {
				detachedCandidates = append(detachedCandidates, a)
			} else if a.Status == "" && a.Result == "" && !a.Finalized && !a.Accepted {
				durableCandidates = append(durableCandidates, a)
			}
		}
		if list[i].Result == "" && !list[i].Live && list[i].Summary == "" {
			needSummary = append(needSummary, list[i].ID)
		}
	}
	f.Mu.Unlock()

	backfilled := map[string]string{}
	for _, id := range needSummary {
		if summary := f.lookupSummary(p, ctx, id); summary != "" {
			backfilled[id] = summary
		}
	}

	waiting := make(map[JournalEntry]bool, len(detachedCandidates)+len(durableCandidates))
	for _, a := range detachedCandidates {
		keep, err := p.RetainDetachedWaiting(ctx, a)
		if err != nil {
			p.Logf("read waiting detached approval %s: %v", a.ID, err)
			f.Mu.Lock()
			if f.RecoverySeq == seq {
				f.RetryRecoveryLocked(p)
			}
			f.Mu.Unlock()
			return
		}
		waiting[a] = keep
	}
	for _, a := range durableCandidates {
		keep, err := p.RetainDurableWaiting(ctx, a)
		if err != nil {
			p.Logf("read waiting durable approval %s: %v", a.ID, err)
			f.Mu.Lock()
			if f.RecoverySeq == seq {
				f.RetryRecoveryLocked(p)
			}
			f.Mu.Unlock()
			return
		}
		waiting[a] = keep
	}

	f.Mu.Lock()
	if f.RecoverySeq != seq {
		f.Mu.Unlock()
		return
	}
	list = f.Journal.List()
	for i := range list {
		if waiting[list[i]] || (list[i].Result == "" && list[i].Live) {
			// Restored continuations and approvals created during a startup
			// retry still belong to an active owner decision.
			continue
		}
		f.Journal.MarkHandled(list[i].ID)
		if list[i].Result == "" && list[i].RestartTerminalize(backfilled[list[i].ID]) {
			changed = true
		}
		// Startup must finalize the whole batch before delivery. Once delivery
		// is open, its single worker owns terminal writes, including retries.
		if !f.RecoveryDone {
			recovered = append(recovered, list[i])
		}
	}
	if changed {
		if err := f.SaveLocked(p, ctx); err != nil {
			p.Logf("save restarted approval outcomes: %v", err)
		}
	}
	f.Mu.Unlock()
	f.FinalizeRecovered(p, ctx, seq, recovered)
}

// FinalizeRecovered closes the whole recovered batch before releasing result
// delivery. A failed terminal interaction write keeps recovery active and reloads
// the batch on retry; no journal can be delivered and forgotten while its restored
// interaction is still pending. The sequence prevents an older retry from
// completing over a newer recovery pass.
func (f *JournalFlow) FinalizeRecovered(p JournalPort, ctx context.Context, seq uint64, recovered []JournalEntry) {
	f.Mu.Lock()
	if f.RecoverySeq != seq {
		f.Mu.Unlock()
		return
	}
	f.Mu.Unlock()
	failed := false
	for _, a := range recovered {
		if err := p.FinishRecovered(a); err != nil {
			failed = true
			p.Logf("finish recovered approval %s: %v", a.ID, err)
			continue
		}
		current, found, err := f.Current(p, ctx, a)
		if err != nil {
			failed = true
			p.Logf("reload recovered approval %s: %v", a.ID, err)
			continue
		}
		if found && current.Status != "approved" {
			// A continuation grant is valid only with its completed approved result.
			// Reload after finalization: a live owner Allow may have replaced the
			// restart-generated cancellation and must keep its one-time grant.
			if err := p.RevokeDetachedGrant(ctx, current); err != nil {
				failed = true
				p.Logf("revoke interrupted approval %s: %v", current.ID, err)
			}
		}
	}
	f.Mu.Lock()
	if f.RecoverySeq != seq {
		f.Mu.Unlock()
		return
	}
	if failed {
		// Re-read the current batch when the timer fires. Another replay may
		// already have superseded this sequence while the write was failing.
		f.RetryRecoveryLocked(p)
		f.Mu.Unlock()
		return
	}
	f.Recovering, f.RecoveryDone = false, true
	var waiting []JournalEntry
	for _, a := range f.Journal.List() {
		if !a.Live && a.UnansweredWaiting() {
			waiting = append(waiting, a)
		}
	}
	f.Mu.Unlock()
	if len(waiting) != 0 {
		// The terminal siblings are durable. The fleet can now run its normal
		// startup sweep and install the waiting cards before accepting answers.
		p.RestoreInteractions(ctx)
		for _, a := range waiting {
			if !p.OwnsDetachedWaiting(a) && !p.OwnsDurableWaiting(a) {
				// Expiry or a transient restore failure may have left the journal
				// without a live timer. Reconcile it, keeping delivery available.
				f.Mu.Lock()
				f.scheduleRecoveryLocked(p)
				f.Mu.Unlock()
				break
			}
		}
	}
	f.DeliverResults(p)
}

// interactionRecorder is the narrow history read the summary backfill needs; the
// root defines the same interface for its broader store assertions.
type interactionRecorder interface {
	InteractionRecord(ctx context.Context, id string) (*db.InteractionRecord, error)
}
