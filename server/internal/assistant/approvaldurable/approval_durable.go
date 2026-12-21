package approvaldurable

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"time"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// ErrDRQuarantined is returned when approval execution is refused because the manager is in DR quarantine safe mode.
var ErrDRQuarantined = &rpc.Error{Code: assistantwire.CodeDRQuarantined, Message: "approval execution refused: manager is in DR quarantine safe mode"}

// ErrExecutionUncertain distinguishes a durable interrupted/unknown apply from an operation that is known not to have
// started: a claim wraps it when the card's row says an earlier execution began. A restored owner claim must never
// turn the former into a confident cancellation or run it again. The root's approval journal wraps it too
// (errApprovalExecutionUncertain).
var ErrExecutionUncertain = errors.New("the earlier approval execution outcome is uncertain")

// preparedApprovalStore is the durable storage seam for manager-owned prepared approvals (#21461).
type preparedApprovalStore interface {
	SavePreparedApproval(ctx context.Context, interactionID string, createdAt, expiresAt time.Time, family, toolName, machineID, sessionID, idempotencyToken string, envelope []byte) error
	UpdatePreparedApprovalExpiry(ctx context.Context, interactionID string, createdAt, expiresAt time.Time, envelope []byte) error
	GetPreparedApproval(ctx context.Context, interactionID string) (state string, createdAt, expiresAt time.Time, envelope []byte, found bool, err error)
	ClaimPreparedApprovalExecution(ctx context.Context, interactionID string, createdAt, now time.Time) (claimed bool, state string, err error)
	FinishPreparedApproval(ctx context.Context, interactionID string, createdAt time.Time, state string) error
	ScanPreparedApprovalsByState(ctx context.Context, state string, visit func(interactionID string, createdAt, expiresAt time.Time, envelope []byte) error) error
}

// interactionRecords is the store's interaction history (the root's interactionRecorder, fleet_delegate.go): a card's
// stored row, which a durable card's restart checks it against.
type interactionRecords interface {
	InteractionRecord(ctx context.Context, id string) (*db.InteractionRecord, error)
}

// extDurableExecutor is implemented by extmgr.Manager for extension-owned prepared approval families.
type extDurableExecutor interface {
	ExecuteDurableApproval(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error)
}

type preparedExecutor func(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error)
type preparedDiscarder func(ctx context.Context, d approvalops.Durable, status string)

type preparedExecutorEntry struct {
	execute preparedExecutor
	discard preparedDiscarder
}

type preparedExecutorBook struct {
	mu          sync.RWMutex
	initialized bool
	entries     map[string]preparedExecutorEntry
}

func (c *Component) ensurePreparedExecutorsLocked() {
	b := &c.preparedExec
	if b.initialized {
		return
	}
	b.initialized = true
	if b.entries == nil {
		b.entries = map[string]preparedExecutorEntry{}
	}
	b.entries[approvalops.FamilyAssistantSetting] = preparedExecutorEntry{execute: c.executeDurableAssistantSetting}
	b.entries[approvalops.FamilyExternalSources] = preparedExecutorEntry{execute: c.host.ExecuteExternalSources}
	b.entries[approvalops.FamilyRepositoryAdd] = preparedExecutorEntry{execute: c.host.ExecuteRepositoryAdd}
	b.entries[approvalops.FamilyMessageSend] = preparedExecutorEntry{
		execute: c.host.ExecuteMessageSend,
		discard: c.host.DiscardMessageSend,
	}
	if c.host.HubKeepsSettings() {
		b.entries[approvalops.FamilyHubSetting] = preparedExecutorEntry{
			execute: c.executeDurableHubSetting,
			discard: c.discardDurableHubSetting,
		}
	}
}

// SetExtensions takes the extensions' tools (the root's ExtensionTools): the extension families run on them when
// they execute a durable approval themselves (extmgr.Manager), and have no executor otherwise.
func (c *Component) SetExtensions(e any) {
	b := &c.preparedExec
	b.mu.Lock()
	defer b.mu.Unlock()
	c.ensurePreparedExecutorsLocked()
	extFamilies := []string{
		approvalops.FamilyExtConnector,
		approvalops.FamilyExtSetting,
		approvalops.FamilyExtSubscription,
	}
	if exec, ok := e.(extDurableExecutor); ok {
		entry := preparedExecutorEntry{execute: exec.ExecuteDurableApproval}
		for _, family := range extFamilies {
			b.entries[family] = entry
		}
		return
	}
	for _, family := range extFamilies {
		delete(b.entries, family)
	}
}

func (c *Component) preparedExecutorFor(family string) (preparedExecutorEntry, bool) {
	b := &c.preparedExec
	b.mu.RLock()
	initialized := b.initialized
	var entry preparedExecutorEntry
	var ok bool
	if initialized {
		entry, ok = b.entries[family]
	}
	b.mu.RUnlock()
	if initialized {
		return entry, ok && entry.execute != nil
	}
	b.mu.Lock()
	c.ensurePreparedExecutorsLocked()
	entry, ok = b.entries[family]
	b.mu.Unlock()
	return entry, ok && entry.execute != nil
}

func (c *Component) hasPreparedExecutor(family string) bool {
	_, ok := c.preparedExecutorFor(family)
	return ok
}

func sameDurableOccurrence(d approvalops.Durable, ix proto.Interaction) bool {
	if d.InteractionID() != "" && d.InteractionID() != ix.ID {
		return false
	}
	if d.MachineID() != ix.MachineID || d.SessionID() != ix.SessionID {
		return false
	}
	if !d.CreatedAt().IsZero() && !ix.CreatedAt.IsZero() {
		return d.CreatedAt().Equal(ix.CreatedAt)
	}
	return true
}

func sameTimestampMicro(a, b time.Time) bool {
	return a.UTC().Truncate(time.Microsecond).Equal(b.UTC().Truncate(time.Microsecond))
}

// TerminalState is the prepared_approvals state a card's row ends in when the card ended with status (the approval
// journal's status).
func TerminalState(status string) string {
	switch status {
	case "resolved":
		return db.PreparedApprovalCompleted
	case "denied":
		return db.PreparedApprovalDenied
	case "expired":
		return db.PreparedApprovalExpired
	case "failed":
		return db.PreparedApprovalFailed
	default:
		return db.PreparedApprovalCancelled
	}
}

// Persist validates and persists a durable descriptor before the
// pending card is recorded in interactions. On failure or unsupported store, it
// returns (nil, false) so the card falls back to non-resumable in-process mode.
func (c *Component) Persist(ctx context.Context, ix proto.Interaction, op approvalops.Operation) (*approvalops.Durable, bool) {
	return c.PersistTracked(ctx, ix, op, nil)
}

// SaveExpiry moves the stored row of card ix's durable descriptor d to deadline, and returns the
// descriptor with that deadline for the card to keep. It returns nil and no error when there is no store to keep it.
func (c *Component) SaveExpiry(ctx context.Context, ix proto.Interaction, d approvalops.Durable, deadline time.Time) (*approvalops.Durable, error) {
	st, ok := c.host.Store().(preparedApprovalStore)
	if !ok {
		return nil, nil
	}
	updated := d.WithExpiresAt(deadline)
	envelope, err := json.Marshal(updated)
	if err != nil {
		return nil, err
	}
	writeCtx, cancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
	defer cancel()
	if err := st.UpdatePreparedApprovalExpiry(writeCtx, ix.ID, ix.CreatedAt, deadline, envelope); err != nil {
		return nil, err
	}
	return &updated, nil
}

// Claim claims card ix's durable row for the one execution of the owner's answer. It wraps approvalops.ErrNotApplied
// when the row cannot be claimed, and ErrExecutionUncertain when an earlier execution began.
func (c *Component) Claim(ctx context.Context, ix proto.Interaction, d *approvalops.Durable) error {
	if c.host != nil && c.host.Hello(ctx).Assistant.DRQuarantine {
		return ErrDRQuarantined
	}
	if d == nil {
		return nil
	}
	st, ok := c.host.Store().(preparedApprovalStore)
	if !ok {
		return nil
	}
	claimCtx, cancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
	defer cancel()
	claimed, state, err := st.ClaimPreparedApprovalExecution(claimCtx, ix.ID, ix.CreatedAt, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("%w: claim durable approval execution: %v", approvalops.ErrNotApplied, err)
	}
	if claimed {
		return nil
	}
	if state == db.PreparedApprovalWithdrawn {
		return fmt.Errorf("%w: %w", ErrWithdrawn, approvalops.ErrNotApplied)
	}
	if state == db.PreparedApprovalExecuting || state == db.PreparedApprovalFailed || state == db.PreparedApprovalUncertain {
		return fmt.Errorf("%w: durable approval state is %s", ErrExecutionUncertain, state)
	}
	return fmt.Errorf("%w: durable approval is no longer claimable (%s)", approvalops.ErrNotApplied, cmp.Or(state, "missing"))
}

// Finish ends card ix's durable row in state (a db.PreparedApproval* state); a failed write is only logged.
func (c *Component) Finish(ctx context.Context, ix proto.Interaction, d *approvalops.Durable, state string) {
	c.ClearCardNotice(ix.ID, ix.CreatedAt)
	if d == nil {
		return
	}
	st, ok := c.host.Store().(preparedApprovalStore)
	if !ok {
		return
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), c.host.HistoryTimeout())
	defer cancel()
	if err := st.FinishPreparedApproval(writeCtx, ix.ID, ix.CreatedAt, state); err != nil {
		c.host.Logf("finish prepared approval %s (%s): %v", ix.ID, state, err)
	}
}

func readPreparedApprovalWithClock(ctx context.Context, st preparedApprovalStore, id string) (state string, createdAt, expiresAt, dbNow time.Time, envelope []byte, found bool, err error) {
	if lst, ok := st.(preparedApprovalLifecycleStore); ok {
		row, okFound, qErr := lst.GetPreparedApprovalLifecycle(ctx, id)
		return row.State, row.CreatedAt, row.ExpiresAt, row.DBNow, row.Envelope, okFound, qErr
	}
	state, createdAt, expiresAt, envelope, found, err = st.GetPreparedApproval(ctx, id)
	return state, createdAt, expiresAt, time.Time{}, envelope, found, err
}

// FinishExpired ends the durable row of card ix, which the restart's sweep cancelled, if it still waits: expired when
// its deadline passed, cancelled otherwise.
func (c *Component) FinishExpired(ctx context.Context, ix proto.Interaction) {
	c.ClearCardNotice(ix.ID, ix.CreatedAt)
	st, ok := c.host.Store().(preparedApprovalStore)
	if !ok {
		return
	}
	readCtx, cancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
	state, createdAt, expiresAt, dbNow, envelope, found, err := readPreparedApprovalWithClock(readCtx, st, ix.ID)
	cancel()
	if err != nil || !found || state != db.PreparedApprovalPending {
		return
	}
	var d approvalops.Durable
	if json.Unmarshal(envelope, &d) == nil {
		if !ix.CreatedAt.IsZero() && !d.CreatedAt().IsZero() && !d.CreatedAt().Equal(ix.CreatedAt) {
			return
		}
	} else if !ix.CreatedAt.IsZero() && !sameTimestampMicro(createdAt, ix.CreatedAt) {
		return
	}
	refNow := time.Now()
	if !dbNow.IsZero() {
		refNow = dbNow
	}
	targetState := db.PreparedApprovalCancelled
	if !expiresAt.After(refNow) {
		targetState = db.PreparedApprovalExpired
	}
	writeCtx, cancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
	_ = st.FinishPreparedApproval(writeCtx, ix.ID, createdAt, targetState)
	cancel()
}

// ReconcileInterrupted scans prepared_approvals rows left in 'executing' or
// 'composing' by a previous manager crash. Executing rows are NEVER re-executed
// (marked 'failed' with uncertain-outcome notice); orphaned composing rows are
// cancelled and their placeholder journal entries aborted.
func (c *Component) ReconcileInterrupted(ctx context.Context) {
	c.ReconcileInterruptedWithAbort(ctx, nil)
}

// ReconcileInterruptedWithAbort is ReconcileInterrupted with the root's locked
// journal abort hook so orphaned 'composing' entries are removed cleanly under
// the root's journal mutex without a self-relay notice.
func (c *Component) ReconcileInterruptedWithAbort(ctx context.Context, abortJournal func(context.Context, proto.Interaction)) {
	c.ReconcileInterruptedSends(ctx)
	st, ok := c.host.Store().(preparedApprovalStore)
	if !ok {
		return
	}
	c.reconcileExecutingRows(ctx, st)
	c.reconcileComposingRows(ctx, st, abortJournal)
}

func (c *Component) reconcileExecutingRows(ctx context.Context, st preparedApprovalStore) {
	type interruptedRow struct {
		id        string
		createdAt time.Time
		envelope  []byte
	}
	var rows []interruptedRow
	readCtx, cancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
	err := st.ScanPreparedApprovalsByState(readCtx, db.PreparedApprovalExecuting, func(id string, createdAt, _ time.Time, envelope []byte) error {
		rows = append(rows, interruptedRow{id: id, createdAt: createdAt, envelope: append([]byte(nil), envelope...)})
		return nil
	})
	cancel()
	if err != nil {
		c.host.Logf("scan interrupted prepared approvals: %v", err)
		return
	}
	for _, row := range rows {
		var d approvalops.Durable
		hasDurable := json.Unmarshal(row.envelope, &d) == nil

		// Never touch an execution actively owned by this live manager process.
		liveCreatedAt, live := c.host.LivePreparedCreatedAt(row.id)
		ownedByLive := live &&
			(sameTimestampMicro(liveCreatedAt, row.createdAt) || (hasDurable && liveCreatedAt.Equal(d.CreatedAt())))
		if ownedByLive {
			continue
		}

		writeCtx, cancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
		finErr := st.FinishPreparedApproval(writeCtx, row.id, row.createdAt, db.PreparedApprovalFailed)
		cancel()
		if finErr != nil {
			c.host.Logf("mark interrupted prepared approval %s failed: %v", row.id, finErr)
			continue
		}

		ix := proto.Interaction{
			ID:        row.id,
			Kind:      proto.IxPermission,
			CreatedAt: row.createdAt,
		}
		if hasDurable {
			ix.MachineID = d.MachineID()
			ix.SessionID = d.SessionID()
			ix.ToolName = d.ToolName()
			ix.DecisionClass = d.DecisionClass()
			ix.Private = d.Private()
			if !d.CreatedAt().IsZero() {
				ix.CreatedAt = d.CreatedAt()
			}
		}
		if recStore, ok := c.host.Store().(interactionRecords); ok {
			rcCtx, rcCancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
			rec, rcErr := recStore.InteractionRecord(rcCtx, row.id)
			rcCancel()
			if rcErr == nil && rec != nil && sameTimestampMicro(rec.Interaction.CreatedAt, row.createdAt) {
				ix = rec.Interaction
			}
		}
		r := proto.Resolution{Dismiss: true, Reason: "assistant_restarted"}
		histErr := c.host.RecordEndBy(ix, "failed", db.EndedByCleared, &r)
		c.host.TellResolved(assistantwire.FleetResolved{ID: assistantwire.FleetResolvedID(ix.ID), CreatedAt: ix.CreatedAt})
		if ix.MachineID != "" && ix.SessionID != "" {
			c.host.FinishJournal(ctx, ix, "failed", journalUncertainApplyText, histErr == nil)
		}
	}
}

// RetainWaiting says whether the journal's waiting durable card id, created at createdAt, is still to be kept
// after a restart: the live manager owns it (owns), or its prepared_approvals row and its interaction both still wait,
// unexpired, for an answer that a known executor can carry out.
func (c *Component) RetainWaiting(ctx context.Context, id string, createdAt time.Time, owns func() bool) (bool, error) {
	return c.RetainWaitingWithAbort(ctx, JournalEntry{ID: id, CreatedAt: createdAt}, owns, nil)
}

// RetainWaitingWithAbort is RetainWaiting with the root's locked journal abort hook so an
// unfinished journal entry whose durable row already transitioned to 'withdrawn' before a crash
// is cleanly aborted instead of being terminalized as a generic restart cancellation.
func (c *Component) RetainWaitingWithAbort(ctx context.Context, entry JournalEntry, owns func() bool, abortJournal func(context.Context, proto.Interaction)) (bool, error) {
	if owns() {
		return true, nil
	}
	st, ok := c.host.Store().(preparedApprovalStore)
	if !ok {
		return false, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
	defer cancel()
	state, storedAt, expiresAt, dbNow, envelope, found, err := readPreparedApprovalWithClock(readCtx, st, entry.ID)
	if err != nil {
		return false, err
	}
	if !found {
		return false, nil
	}
	var d approvalops.Durable
	hasDurable := len(envelope) > 0 && json.Unmarshal(envelope, &d) == nil && d.Family() != ""
	if state == db.PreparedApprovalWithdrawn {
		matches := entry.CreatedAt.IsZero() || sameTimestampMicro(storedAt, entry.CreatedAt) || (hasDurable && d.CreatedAt().Equal(entry.CreatedAt))
		if matches {
			var rec *db.InteractionRecord
			if recorder, ok := c.host.Store().(interactionRecords); ok {
				var recErr error
				rec, recErr = recorder.InteractionRecord(readCtx, entry.ID)
				if recErr != nil {
					return false, recErr
				}
			}
			occurAt := storedAt
			if hasDurable && !d.CreatedAt().IsZero() {
				occurAt = d.CreatedAt()
			}
			ix := entry.JournalInteraction()
			if ix.CreatedAt.IsZero() {
				ix.CreatedAt = occurAt
			}
			if hasDurable {
				ix.MachineID = cmp.Or(d.MachineID(), ix.MachineID)
				ix.SessionID = cmp.Or(d.SessionID(), ix.SessionID)
				ix.ToolName = cmp.Or(d.ToolName(), ix.ToolName)
				ix.DecisionClass = d.DecisionClass()
				ix.Private = d.Private()
			}
			recMatched := rec != nil && sameInteractionOrigin(ix, rec.Interaction) &&
				(sameTimestampMicro(rec.Interaction.CreatedAt, occurAt) || sameTimestampMicro(rec.Interaction.CreatedAt, storedAt))
			if recMatched {
				ix = rec.Interaction
			}
			journalIx := entry.JournalInteraction()
			if hasDurable || recMatched {
				if err := c.finalizeWithdrawnInteraction(ctx, ix, &journalIx, abortJournal, nil); err != nil {
					return false, err
				}
			} else {
				c.ClearCardNotice(ix.ID, ix.CreatedAt)
				c.abortJournalEntry(ctx, journalIx, abortJournal)
			}
		}
		return false, nil
	}
	if state == db.PreparedApprovalUncertain {
		matches := entry.CreatedAt.IsZero() || sameTimestampMicro(storedAt, entry.CreatedAt) || (hasDurable && d.CreatedAt().Equal(entry.CreatedAt))
		if matches {
			var rec *db.InteractionRecord
			if recorder, ok := c.host.Store().(interactionRecords); ok {
				var recErr error
				rec, recErr = recorder.InteractionRecord(readCtx, entry.ID)
				if recErr != nil {
					return false, recErr
				}
			}
			occurAt := storedAt
			if hasDurable && !d.CreatedAt().IsZero() {
				occurAt = d.CreatedAt()
			}
			ix := entry.JournalInteraction()
			if ix.CreatedAt.IsZero() {
				ix.CreatedAt = occurAt
			}
			if hasDurable {
				ix.MachineID = cmp.Or(d.MachineID(), ix.MachineID)
				ix.SessionID = cmp.Or(d.SessionID(), ix.SessionID)
				ix.ToolName = cmp.Or(d.ToolName(), ix.ToolName)
				ix.DecisionClass = d.DecisionClass()
				ix.Private = d.Private()
			}
			if rec != nil && sameInteractionOrigin(ix, rec.Interaction) &&
				(sameTimestampMicro(rec.Interaction.CreatedAt, occurAt) || sameTimestampMicro(rec.Interaction.CreatedAt, storedAt)) {
				ix = rec.Interaction
			}
			c.ClearCardNotice(ix.ID, ix.CreatedAt)
			res := proto.Resolution{Dismiss: true, Reason: "assistant_restarted"}
			histErr := c.host.RecordEnd(ix, "failed", &res)
			c.host.TellResolved(assistantwire.FleetResolved{ID: assistantwire.FleetResolvedID(ix.ID), CreatedAt: ix.CreatedAt})
			journalIx := ix
			if !entry.CreatedAt.IsZero() {
				journalIx.CreatedAt = entry.CreatedAt
			}
			if journalIx.MachineID != "" && journalIx.SessionID != "" {
				c.host.FinishJournal(ctx, journalIx, "failed", journalUncertainApplyText, histErr == nil)
			}
		}
		return false, nil
	}
	if state != db.PreparedApprovalPending || !hasDurable {
		return false, nil
	}
	recorder, ok := c.host.Store().(interactionRecords)
	if !ok {
		return false, nil
	}
	if !entry.CreatedAt.IsZero() && !d.CreatedAt().Equal(entry.CreatedAt) && !sameTimestampMicro(storedAt, entry.CreatedAt) {
		return false, nil
	}
	if !c.hasPreparedExecutor(d.Family()) {
		return false, nil
	}
	now := time.Now()
	refNow := now
	if !dbNow.IsZero() {
		refNow = dbNow
	}
	if !expiresAt.After(refNow) {
		return false, nil
	}
	rec, err := recorder.InteractionRecord(readCtx, entry.ID)
	if err != nil {
		return false, err
	}
	if rec != nil && rec.Status == "pending" && rec.Interaction.Resumable && rec.Interaction.ExpiresAt.After(now) &&
		sameDurableOccurrence(d, rec.Interaction) {
		return true, nil
	}
	return owns(), nil
}

// RestoreSnapshot is what a restart read of a card's prepared_approvals row found (ReadForRestore), for RestoreLocked
// and FinalizeUnrestored.
type RestoreSnapshot struct {
	found        bool
	state        string
	createdAt    time.Time
	expiresAt    time.Time
	dbNow        time.Time
	durable      approvalops.Durable
	validDurable bool
	hasJournal   bool
}

// Found says whether the card has a prepared_approvals row.
func (snap RestoreSnapshot) Found() bool { return snap.found }

// HasJournal says whether the card has an approval journal entry, which it gets once the call that asked stopped
// waiting for the answer.
func (snap RestoreSnapshot) HasJournal() bool { return snap.hasJournal }

// ReadForRestore reads the prepared_approvals row of card ix, which a restart is about to restore, from store; a card
// that is no durable prepared approval has none.
func (c *Component) ReadForRestore(ctx context.Context, store platform.Store, ix proto.Interaction) (RestoreSnapshot, error) {
	if ix.Detachable || ix.Kind != proto.IxPermission || !ix.Resumable || c.host.RestoresItself(ix) {
		return RestoreSnapshot{}, nil
	}
	st, ok := store.(preparedApprovalStore)
	if !ok {
		return RestoreSnapshot{}, nil
	}
	readCtx, cancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
	state, createdAt, expiresAt, dbNow, envelope, found, err := readPreparedApprovalWithClock(readCtx, st, ix.ID)
	cancel()
	if err != nil {
		return RestoreSnapshot{}, err
	}
	if !found {
		return RestoreSnapshot{}, nil
	}
	snap := RestoreSnapshot{
		found:     true,
		state:     state,
		createdAt: createdAt,
		expiresAt: expiresAt,
		dbNow:     dbNow,
	}
	if err := json.Unmarshal(envelope, &snap.durable); err == nil {
		snap.validDurable = true
	}
	jCtx, jCancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
	hasJournal, jErr := c.host.HasApprovalJournal(jCtx, ix)
	jCancel()
	if jErr != nil {
		return RestoreSnapshot{}, jErr
	}
	snap.hasJournal = hasJournal
	return snap, nil
}

// RestoreLocked decides how a pending durable prepared card comes back, under the root's fleet lock: kept as it was
// (no row of its own), rehydrated, or not restored (cleanupState says how its row ends). To rehydrate it, it hands arm
// the operation that executes the owner's answer and the card's deadline. It returns (keep,
// promotePreDetachDeadline, needsCleanup).
func (c *Component) RestoreLocked(stored proto.Interaction, snap RestoreSnapshot, arm func(op approvalops.Operation, deadline time.Time)) (keep bool, promoteDeadline time.Time, cleanupState string) {
	if !snap.found {
		return true, time.Time{}, ""
	}
	// If the durable row belongs to an older occurrence under a reused ID, ignore it.
	if snap.validDurable && !snap.durable.CreatedAt().IsZero() && !snap.durable.CreatedAt().Equal(stored.CreatedAt) {
		return true, time.Time{}, ""
	}
	if !snap.validDurable && !sameTimestampMicro(snap.createdAt, stored.CreatedAt) {
		return true, time.Time{}, ""
	}
	if snap.state != db.PreparedApprovalPending {
		// Interrupted 'executing' or already-terminal row: never restore as pending.
		return false, time.Time{}, snap.state
	}
	now := time.Now()
	if !snap.validDurable || !sameDurableOccurrence(snap.durable, stored) {
		return false, time.Time{}, db.PreparedApprovalCancelled
	}
	execEntry, hasExec := c.preparedExecutorFor(snap.durable.Family())
	if !hasExec {
		return false, time.Time{}, db.PreparedApprovalCancelled
	}
	refNow := now
	if !snap.dbNow.IsZero() {
		refNow = snap.dbNow
	}
	if !snap.expiresAt.After(refNow) || !stored.ExpiresAt.After(now) {
		return false, time.Time{}, db.PreparedApprovalExpired
	}

	effectiveDeadline := stored.ExpiresAt.UTC()
	var durableExpires time.Time
	if !snap.dbNow.IsZero() {
		remDB := snap.expiresAt.Sub(snap.dbNow)
		durableExpires = now.Add(remDB).UTC()
		if !snap.durable.ExpiresAt().IsZero() {
			remDurable := snap.durable.ExpiresAt().Sub(now)
			if diff := remDurable - remDB; diff >= -5*time.Second && diff <= 5*time.Second {
				durableExpires = snap.durable.ExpiresAt().UTC()
			}
		}
	} else {
		durableExpires = snap.expiresAt.UTC()
		if !snap.durable.ExpiresAt().IsZero() && sameTimestampMicro(snap.durable.ExpiresAt(), snap.expiresAt) {
			durableExpires = snap.durable.ExpiresAt().UTC()
		}
	}
	if durableExpires.Before(effectiveDeadline) {
		effectiveDeadline = durableExpires
	}
	// If the manager restarted during the initial 75s wait (before detach wrote a
	// journal entry), promote to the remaining 24h window from original creation
	// so the card still lasts 24h total without resetting after subsequent restarts.
	if waitingWindow := c.host.ApprovalWaitingWindow(); !snap.hasJournal && waitingWindow > 0 && !stored.CreatedAt.IsZero() {
		target := stored.CreatedAt.Add(waitingWindow).UTC()
		if target.After(effectiveDeadline) && target.After(now) {
			effectiveDeadline = target
			promoteDeadline = target
		}
	}

	durableCopy := snap.durable.WithExpiresAt(effectiveDeadline)
	op := approvalops.Operation{
		Replacement: durableCopy.Replacement(),
		Denied:      durableCopy.Denied(),
		Unanswered:  durableCopy.Unanswered(),
		Durable:     &durableCopy,
		Apply: func(applyCtx context.Context, r proto.Resolution) (string, error) {
			return execEntry.execute(applyCtx, durableCopy, r)
		},
	}
	if execEntry.discard != nil {
		op.Discard = func(discardCtx context.Context, status string) {
			execEntry.discard(discardCtx, durableCopy, status)
		}
	}
	arm(op, effectiveDeadline)
	return true, promoteDeadline, ""
}

// FinalizeUnrestored reconciles a durable card that could not be restored
// (expired while down, unsupported version, or already terminal in prepared_approvals).
func (c *Component) FinalizeUnrestored(ctx context.Context, ix proto.Interaction, snap RestoreSnapshot, state string) {
	_ = c.FinalizeUnrestoredWithAbort(ctx, ix, snap, state, nil)
}

// FinalizeUnrestoredWithAbort is FinalizeUnrestored with the root's locked journal abort hook
// so a withdrawn row that crashed before journal cleanup has its surviving journal entry aborted
// cleanly rather than replaced with generic restart-cancellation text. A transient interaction
// write failure on a withdrawn row leaves the journal intact and returns an error so startup
// recovery retries the occurrence.
func (c *Component) FinalizeUnrestoredWithAbort(ctx context.Context, ix proto.Interaction, snap RestoreSnapshot, state string, abortJournal func(context.Context, proto.Interaction)) error {
	if state == db.PreparedApprovalExecuting {
		c.ClearCardNotice(ix.ID, ix.CreatedAt)
		c.ReconcileInterruptedWithAbort(ctx, abortJournal)
		return nil
	}
	if st, ok := c.host.Store().(preparedApprovalStore); ok && snap.state == db.PreparedApprovalPending {
		writeCtx, cancel := context.WithTimeout(ctx, c.host.HistoryTimeout())
		_ = st.FinishPreparedApproval(writeCtx, ix.ID, snap.createdAt, state)
		cancel()
	}
	if state == db.PreparedApprovalWithdrawn {
		var journalIx *proto.Interaction
		if snap.hasJournal {
			j := ix
			journalIx = &j
		}
		return c.finalizeWithdrawnInteraction(ctx, ix, journalIx, abortJournal, nil)
	}
	c.ClearCardNotice(ix.ID, ix.CreatedAt)
	historyStatus := "cancelled"
	journalStatus := "cancelled"
	res := proto.Resolution{Dismiss: true, Reason: "assistant_restarted"}
	notice := prompts.ApprovalRestartCancelledText
	switch state {
	case db.PreparedApprovalExpired:
		historyStatus = "expired"
		journalStatus = "expired"
		res = proto.Resolution{Dismiss: true, Reason: proto.DismissedExpired}
		notice = "The approval window ended before the owner answered; nothing was executed."
	case db.PreparedApprovalFailed, db.PreparedApprovalUncertain:
		historyStatus = "failed"
		journalStatus = "failed"
		notice = journalUncertainApplyText
	case db.PreparedApprovalCompleted:
		historyStatus = "resolved"
		journalStatus = "resolved"
		allow := true
		res = proto.Resolution{Allow: &allow}
	case db.PreparedApprovalDenied:
		historyStatus = "resolved"
		journalStatus = "denied"
		allow := false
		res = proto.Resolution{Allow: &allow}
	}
	histErr := c.host.RecordEnd(ix, historyStatus, &res)
	c.host.TellResolved(assistantwire.FleetResolved{ID: assistantwire.FleetResolvedID(ix.ID), CreatedAt: ix.CreatedAt})
	if snap.hasJournal && ix.MachineID != "" && ix.SessionID != "" &&
		(state == db.PreparedApprovalExpired || state == db.PreparedApprovalCancelled || state == db.PreparedApprovalFailed || state == db.PreparedApprovalUncertain) {
		c.host.FinishJournal(ctx, ix, journalStatus, notice, histErr == nil)
	}
	return nil
}

// ---- Assistant durable builders and deterministic executors ----

type assistantSettingDurableArgs struct {
	Action string          `json:"action"`
	Key    string          `json:"key"`
	Value  json.RawMessage `json:"value,omitempty"`
}

type assistantSettingDurableMeta struct {
	Lang                string `json:"lang"`
	Proposal            string `json:"proposal"`
	ExpectedDigest      string `json:"expected_digest"`
	ApplyChecksProposal bool   `json:"apply_checks_proposal,omitempty"`
}

// BuildAssistantSetting is the durable descriptor of a persona_settings card that changes one of the assistant's own
// settings, or applies a batch of them (action settings.BatchAction); nil for a sensitive change, which a restart
// never resumes.
func BuildAssistantSetting(
	call assistantwire.ToolCall,
	toolName, action, key string,
	value json.RawMessage,
	lang i18n.Lang,
	proposal, expectedDigest string,
	sensitive, applyChecksProposal bool,
	card proto.Interaction,
	replacement, denied, unanswered string,
) *approvalops.Durable {
	if sensitive {
		return nil
	}
	rawArgs, err := json.Marshal(assistantSettingDurableArgs{Action: action, Key: key, Value: value})
	if err != nil {
		return nil
	}
	d, err := approvalops.NewDurable(approvalops.FamilyAssistantSetting, toolName, rawArgs)
	if err != nil {
		return nil
	}
	d, err = d.WithMeta(assistantSettingDurableMeta{
		Lang:                string(lang),
		Proposal:            proposal,
		ExpectedDigest:      expectedDigest,
		ApplyChecksProposal: applyChecksProposal,
	})
	if err != nil {
		return nil
	}
	d = d.WithOrigin(call.MachineID, call.SessionID).
		WithPolicy(card.DecisionClass, card.Private, false).
		WithOccurrence(card.ID, card.CreatedAt, card.ExpiresAt).
		WithOutcomeText(replacement, denied, unanswered)
	return &d
}

func (c *Component) executeDurableAssistantSetting(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error) {
	if !r.UserAllowed() || (d.Private() && r.Remembered) {
		return "", fmt.Errorf("%w: owner confirmation is required", approvalops.ErrNotApplied)
	}
	var a assistantSettingDurableArgs
	if err := json.Unmarshal(d.CanonicalArgs(), &a); err != nil {
		return "", fmt.Errorf("%w: invalid durable setting arguments: %v", approvalops.ErrNotApplied, err)
	}
	var meta assistantSettingDurableMeta
	if err := json.Unmarshal(d.Meta(), &meta); err != nil || meta.Proposal == "" {
		return "", fmt.Errorf("%w: invalid durable setting metadata", approvalops.ErrNotApplied)
	}
	call := assistantwire.ToolCall{MachineID: d.MachineID(), SessionID: d.SessionID(), Name: d.ToolName()}
	if a.Action == settings.BatchAction && len(a.Value) > 0 {
		req, err := settings.ParseBatchDurable(a.Value)
		if err != nil {
			return "", fmt.Errorf("%w: invalid durable batch setting arguments", approvalops.ErrNotApplied)
		}
		l := i18n.Lang(meta.Lang)
		if l == "" {
			l = c.host.Lang(ctx)
		}
		return settings.ApplyBatch(ctx, req, l, c.host.BatchSettingsHooks(call), nil, meta.Proposal, meta.ExpectedDigest)
	}
	return c.host.ApplyOwnSetting(ctx, call, a.Action, a.Key, a.Value, meta.Lang, meta.Proposal, meta.ExpectedDigest)
}

// BuildHubSetting is the durable descriptor of a persona_settings card for a setting the hub keeps; nil when it
// cannot be encoded.
func BuildHubSetting(ix proto.Interaction, replacement, denied, unanswered string) *approvalops.Durable {
	d, err := approvalops.NewDurable(approvalops.FamilyHubSetting, cmp.Or(ix.ToolName, "persona_settings"), json.RawMessage(`{}`))
	if err != nil {
		return nil
	}
	d = d.WithOrigin(ix.MachineID, ix.SessionID).
		WithPolicy(ix.DecisionClass, ix.Private, ix.Secret).
		WithOccurrence(ix.ID, ix.CreatedAt, ix.ExpiresAt).
		WithOutcomeText(replacement, denied, unanswered)
	return &d
}

func (c *Component) executeDurableHubSetting(ctx context.Context, d approvalops.Durable, r proto.Resolution) (string, error) {
	if !r.UserAllowed() || (d.Private() && r.Remembered) {
		return "", fmt.Errorf("%w: owner confirmation is required", approvalops.ErrNotApplied)
	}
	return c.host.ApplyHubSetting(ctx, d.InteractionID(), r)
}

func (c *Component) discardDurableHubSetting(ctx context.Context, d approvalops.Durable, status string) {
	c.host.DiscardHubSetting(ctx, d.InteractionID(), status)
}
