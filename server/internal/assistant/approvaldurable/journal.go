package approvaldurable

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/commandgate"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// JournalSetting is the settings key the approval clarification journal is
// persisted under. It is a wire value: the key never changes.
const JournalSetting = "assistant.approval_clarifications"

// journalRestartCancelledText is the retained restart-cancellation wording, the
// same constant the root's recovery glue uses.
const journalRestartCancelledText = prompts.ApprovalRestartCancelledText

// journalDetachedResultSummary is the fixed display metadata the result marker
// carries for a detached call; only this fixed tool description is safe to repeat.
const journalDetachedResultSummary = "Terminal"

// journalUncertainApplyText is the honest warning for an apply interrupted by a
// restart. It is the single wording source for both recovery classification and
// the restart terminalization write.
const journalUncertainApplyText = "The assistant restarted while the approved operation was executing. Its execution outcome is uncertain: check current state before retrying; do not assume it applied or that nothing changed."

// journalEntry contains delivery state and a minimal safe summary only. In
// particular it has no executable callback, raw tool arguments, secret text,
// Resolution.Values or approval fields. The type itself is unexported so it is
// not an exported-field record; JournalEntry is its exported alias for the root.
//
// JournalEntry is an alias rather than a second exported struct so the persisted
// JSON shape and every field stay exactly as they were in the root package.
type journalEntry struct {
	ID          string    `json:"id"`
	MachineID   string    `json:"machine_id"`
	SessionID   string    `json:"session_id"`
	CreatedAt   time.Time `json:"created_at,omitempty"`
	Fingerprint string    `json:"fingerprint,omitempty"`
	Kind        string    `json:"kind,omitempty"`
	Summary     string    `json:"summary,omitempty"`
	Status      string    `json:"status,omitempty"`
	Result      string    `json:"result,omitempty"`
	// Finalized means this occurrence has a durable terminal interaction record,
	// or a different occurrence under its ID is already terminal and therefore
	// also prevents the original from replaying. Results never deliver without it.
	Finalized bool `json:"finalized,omitempty"`
	Private   bool `json:"private,omitempty"`
	// Continuation marks a detached command result whose retry instruction is
	// valid only while its one-time grant remains unused.
	// WaitingUntil is written with the transition out of the original hook.
	// It identifies the retained decision window in the interaction row.
	WaitingUntil time.Time `json:"waiting_until,omitzero"`
	Continuation bool      `json:"continuation,omitempty"`
	Accepted     bool      `json:"accepted,omitempty"`
	UpdatedAt    time.Time `json:"updated_at"`
	// Live is process-local and never persisted. A delayed startup retry must not
	// mistake an approval created by this process for an interrupted old one.
	Live bool `json:"-"`
}

// JournalEntry is the root package's name for the persisted journal entry. It is
// an alias to the unexported wire type, so no new exported-field record is born.
type JournalEntry = journalEntry

// JournalBook is the durable approval clarification journal: its occurrence
// list, the ids a terminal result was already handled for, and the state
// transitions and pure projection rules. Every field is unexported; the root
// reaches the book only through its behavior. The root's approvalBook mutex
// serializes every call (the delivery and recovery orchestration shares that one
// lock), so the book itself carries no mutex.
type JournalBook struct {
	loaded  bool
	list    []JournalEntry
	handled map[string]bool
}

// Load reads the journal from the narrow settings store once. A nil store leaves
// the book empty but marked loaded, matching the root's prior behavior.
func (b *JournalBook) Load(ctx context.Context, st settingStore) error {
	if b.loaded {
		return nil
	}
	var list []JournalEntry
	if st != nil {
		if _, err := st.Setting(ctx, JournalSetting, &list); err != nil {
			return err
		}
	}
	b.list, b.loaded = list, true
	return nil
}

// Save persists the current list, writing an empty array rather than null.
func (b *JournalBook) Save(ctx context.Context, st settingStore) error {
	if st == nil {
		return nil
	}
	list := b.list
	if list == nil {
		list = []JournalEntry{}
	}
	return st.PutSetting(ctx, JournalSetting, list)
}

// Loaded reports whether the journal was read from the store.
func (b *JournalBook) Loaded() bool { return b.loaded }

// List returns the journal entries. The caller holds the root approval lock; the
// returned slice and its elements are the book's live state.
func (b *JournalBook) List() []JournalEntry { return b.list }

// SetList replaces the journal entries (used by the delivery drain's compaction).
func (b *JournalBook) SetList(list []JournalEntry) { b.list = list }

// ResetLoaded discards the in-memory read so a test or a restart simulation reads
// the store again. It does not touch handled, matching the prior root helper.
func (b *JournalBook) ResetLoaded() {
	b.loaded = false
	b.list = nil
}

// Handled reports whether id's terminal result was already handled.
func (b *JournalBook) Handled(id string) bool { return b.handled[id] }

// MarkHandled records that id's terminal result was handled.
func (b *JournalBook) MarkHandled(id string) {
	if b.handled == nil {
		b.handled = map[string]bool{}
	}
	b.handled[id] = true
}

// Record returns the latest entry matching ix.
func (b *JournalBook) Record(ix proto.Interaction) (JournalEntry, bool) {
	return b.Find(func(a JournalEntry) bool { return a.Matches(ix) })
}

// Find returns the latest entry for which matches is true, scanning newest first.
func (b *JournalBook) Find(matches func(JournalEntry) bool) (JournalEntry, bool) {
	for i := len(b.list) - 1; i >= 0; i-- {
		if matches(b.list[i]) {
			return b.list[i], true
		}
	}
	return JournalEntry{}, false
}

// GrantRecord returns the candidate grant's own journal record. Legacy entries
// carry no fingerprint and match by the grant's creation-time cutoff; newer
// entries match the canonical stored digest exactly.
func (b *JournalBook) GrantRecord(id, fingerprint string, createdAt time.Time) (JournalEntry, bool) {
	digest, _ := commandgate.StoredFingerprintDigest(fingerprint)
	for i := len(b.list) - 1; i >= 0; i-- {
		a := b.list[i]
		if a.ID == id && (a.Fingerprint != "" && digest != "" && a.Fingerprint == digest ||
			a.Fingerprint == "" && DetachedGrantMatchesJournal(fingerprint, createdAt, a.Fingerprint, a.UpdatedAt, a.Status)) {
			return a, true
		}
	}
	return JournalEntry{}, false
}

// Current returns the stored entry for the same occurrence as entry.
func (b *JournalBook) Current(entry JournalEntry) (JournalEntry, bool) {
	i := slices.IndexFunc(b.list, func(a JournalEntry) bool { return a.SameOccurrence(entry) })
	if i < 0 {
		return JournalEntry{}, false
	}
	return b.list[i], true
}

// UpsertOccurrenceLocked inserts ix's occurrence or backfills the matching one,
// returning a pointer into the list and the entry's previous summary. The caller
// holds the root approval lock.
func (b *JournalBook) UpsertOccurrenceLocked(ix proto.Interaction, createdAt time.Time, fingerprint string) (*JournalEntry, string) {
	summary := cardpolicy.SafeInteractionSummary(ix)
	i := slices.IndexFunc(b.list, func(a JournalEntry) bool { return a.Matches(ix) })
	if i < 0 {
		b.list = append(b.list, JournalEntry{ID: ix.ID, MachineID: ix.MachineID, SessionID: ix.SessionID,
			CreatedAt: createdAt, Fingerprint: fingerprint, Kind: ix.Kind, Summary: summary, Private: ix.Private})
		return &b.list[len(b.list)-1], ""
	}
	a := &b.list[i]
	prevSummary := a.Summary
	a.Private = a.Private || ix.Private
	a.Summary, a.Kind = cmp.Or(a.Summary, summary), cmp.Or(a.Kind, ix.Kind)
	if a.CreatedAt.IsZero() {
		a.CreatedAt = createdAt
	}
	a.Fingerprint = cmp.Or(a.Fingerprint, fingerprint)
	return a, prevSummary
}

// Start records the waiting occurrence (or refreshes an existing one) before the
// card is shown. The journal must already be loaded. A persistence failure rolls
// the in-memory change back so the next attempt does not see an unpersisted write.
func (b *JournalBook) Start(ctx context.Context, st settingStore, ix proto.Interaction, createdAt time.Time, fingerprint string, waitingUntil time.Time) error {
	summary := cardpolicy.SafeInteractionSummary(ix)
	if i := slices.IndexFunc(b.list, func(a JournalEntry) bool { return a.Matches(ix) }); i >= 0 {
		old := b.list[i]
		b.list[i].WaitingUntil = waitingUntil
		b.list[i].Live = true
		if b.list[i].Summary == "" {
			b.list[i].Summary = summary
		}
		if b.list[i].Kind == "" {
			b.list[i].Kind = ix.Kind
		}
		if err := b.Save(ctx, st); err != nil {
			b.list[i] = old
			return fmt.Errorf("keep the clarification result journal: %w", err)
		}
		return nil
	}
	b.list = append(b.list, JournalEntry{ID: ix.ID, MachineID: ix.MachineID, SessionID: ix.SessionID,
		CreatedAt: createdAt, Fingerprint: fingerprint, Kind: ix.Kind, Summary: summary, Private: ix.Private, WaitingUntil: waitingUntil,
		UpdatedAt: time.Now().UTC(), Live: true})
	if err := b.Save(ctx, st); err != nil {
		b.list = slices.DeleteFunc(b.list, func(a JournalEntry) bool {
			return a.Matches(ix) && a.Result == ""
		})
		return fmt.Errorf("keep the clarification result journal: %w", err)
	}
	return nil
}

// Applying is persisted immediately before the retained operation executes. A
// restart in this state has an uncertain outcome, never a fabricated cancellation
// or success. The journal must already be loaded.
func (b *JournalBook) Applying(ctx context.Context, st settingStore, ix proto.Interaction, createdAt time.Time, fingerprint string) error {
	a, _ := b.UpsertOccurrenceLocked(ix, createdAt, fingerprint)
	a.Live = true
	if a.Result != "" {
		if a.Status == "failed" {
			return fmt.Errorf("%w: %s", ErrExecutionUncertain, a.Result)
		}
		return errors.New("the approval already has a terminal result")
	}
	a.Status = "applying"
	a.UpdatedAt = time.Now().UTC()
	if err := b.Save(ctx, st); err != nil {
		return fmt.Errorf("save approval execution state: %w", err)
	}
	return nil
}

// Aborted removes a still-empty, unaccepted occurrence whose hook stopped before
// any decision. It returns the persistence error for the root to log.
func (b *JournalBook) Aborted(ctx context.Context, st settingStore, ix proto.Interaction) error {
	b.list = slices.DeleteFunc(b.list, func(a JournalEntry) bool {
		return a.Matches(ix) && a.Status == "" && a.Result == "" && !a.Accepted
	})
	return b.Save(ctx, st)
}

// Finished records the one live claim's honest terminal result. An honest result
// supersedes an unfinished journal's restart-generated cancellation. It returns
// the entry copy and the save error (the root logs and keeps going). A save the
// store refused because the writer lease was lost rolls the book back to what is
// durable: that manager must not deliver a result from memory that contradicts
// the one the next manager recovers from the store. After any other failed save
// (a busy pool, a dropped connection) the book keeps the result, to deliver it.
func (b *JournalBook) Finished(ctx context.Context, st settingStore, ix proto.Interaction, createdAt time.Time, fingerprint string, status, text string, finalized bool) (JournalEntry, error) {
	before, wasHandled := slices.Clone(b.list), b.handled[ix.ID]
	a, prevSummary := b.UpsertOccurrenceLocked(ix, createdAt, fingerprint)
	if !a.Finalized {
		// The one live claim's honest execution result supersedes an unfinished
		// journal's restart-generated cancellation. Without this, recovery could
		// keep and deliver "cancelled" after the owner's operation already ran.
		preserveRecorded := a.Result != "" && a.Status == status &&
			a.Result == cardpolicy.ApprovalResultTextWithSummary(ix.ID, status, prevSummary, text)
		a.Status = status
		if !preserveRecorded {
			a.Result = cardpolicy.ApprovalResultTextWithSummary(ix.ID, status, a.Summary, text)
		}
		a.Continuation = ix.Detachable && status == "approved"
		a.UpdatedAt = time.Now().UTC()
	}
	a.Finalized = a.Finalized || finalized
	b.MarkHandled(ix.ID)
	entry := *a
	err := b.Save(ctx, st)
	if errors.Is(err, db.ErrWriterLeaseLost) {
		b.list = before
		if !wasHandled {
			delete(b.handled, ix.ID)
		}
	}
	return entry, err
}

// RetireResult removes exactly the delivered occurrence and persists when the
// list changed. It returns whether anything was removed and the save error.
func (b *JournalBook) RetireResult(ctx context.Context, st settingStore, a JournalEntry) (bool, error) {
	before := len(b.list)
	b.list = slices.DeleteFunc(b.list, a.SameResult)
	if len(b.list) == before {
		return false, nil
	}
	return true, b.Save(ctx, st)
}

// Finalized marks the occurrence durably terminal. A failed write rolls the flag
// back so the caller can retry; the returned error carries the persistence cause.
func (b *JournalBook) Finalized(ctx context.Context, st settingStore, entry JournalEntry) error {
	i := slices.IndexFunc(b.list, func(a JournalEntry) bool { return a.SameOccurrence(entry) })
	if i < 0 || b.list[i].Finalized {
		return nil
	}
	b.list[i].Finalized = true
	if err := b.Save(ctx, st); err != nil {
		b.list[i].Finalized = false
		return fmt.Errorf("persist finalized approval occurrence: %w", err)
	}
	return nil
}

// AdoptRecoveredTerminal reconciles a stale restart-delivery entry with the
// terminal outcome already durable for the same occurrence. The caller holds the
// fleet mutex and has no matching live claimed card.
func (b *JournalBook) AdoptRecoveredTerminal(ctx context.Context, st settingStore, entry JournalEntry, ix proto.Interaction, status string, resolution *proto.Resolution) (JournalEntry, error) {
	journalStatus := cardpolicy.RecoveredTerminalStatus(ix, status, resolution)
	text := "The terminal outcome already recorded for this exact approval was preserved; restart recovery did not replace it."
	i := slices.IndexFunc(b.list, func(a JournalEntry) bool { return a.SameOccurrence(entry) })
	if i < 0 {
		return JournalEntry{}, errors.New("the recovered approval journal entry disappeared")
	}
	b.list[i].Status = journalStatus
	b.list[i].Result = cardpolicy.ApprovalResultText(ix.ID, journalStatus, text)
	b.list[i].Continuation = ix.Detachable && journalStatus == "approved"
	b.list[i].UpdatedAt = time.Now().UTC()
	if err := b.Save(ctx, st); err != nil {
		return JournalEntry{}, fmt.Errorf("adopt the durable approval outcome: %w", err)
	}
	return b.list[i], nil
}

// RestartTerminalize fills the restart-generated terminal outcome for an entry
// that still has no recorded result during startup reconciliation. It backfills
// the safe summary, maps an interrupted apply to the honest uncertain failure
// and every other unfinished entry to our own restart cancellation, and refreshes
// UpdatedAt only for occurrences that carry a canonical identity. A legacy entry
// has no occurrence fields; its original UpdatedAt is also its occurrence cutoff,
// so leaving it unchanged keeps a later same-ID card from looking like the old
// occurrence. It reports whether the entry was terminalized.
func (a *JournalEntry) RestartTerminalize(backfillSummary string) bool {
	if a.Result != "" {
		return false
	}
	if a.Summary == "" {
		a.Summary = backfillSummary
	}
	if a.Status == "applying" {
		a.Status = "failed"
		a.Result = cardpolicy.ApprovalResultTextWithSummary(a.ID, "failed", a.Summary, journalUncertainApplyText)
	} else {
		a.Status = "cancelled"
		a.Result = cardpolicy.ApprovalResultTextWithSummary(a.ID, "cancelled", a.Summary, journalRestartCancelledText)
	}
	if !a.CreatedAt.IsZero() || a.Fingerprint != "" {
		a.UpdatedAt = time.Now().UTC()
	}
	return true
}

// JournalOccurrence returns the canonical occurrence creation time and, for a
// detachable call, its digest fingerprint.
func JournalOccurrence(ix proto.Interaction) (time.Time, string, error) {
	if ix.Detachable {
		fingerprint, err := commandgate.FingerprintDigest(ix)
		return ix.CreatedAt, fingerprint, err
	}
	return ix.CreatedAt, "", nil
}

// SameOccurrence reports whether two entries name the same id/machine/session and
// occurrence. Fingerprinted entries compare digests; legacy entries fall back to
// equal creation times.
func (a JournalEntry) SameOccurrence(b JournalEntry) bool {
	if a.ID != b.ID || a.MachineID != b.MachineID || a.SessionID != b.SessionID {
		return false
	}
	if a.Fingerprint != "" || b.Fingerprint != "" {
		return a.Fingerprint == b.Fingerprint
	}
	return a.CreatedAt.Equal(b.CreatedAt)
}

// SameResult reports whether two entries are the same occurrence and the same
// recorded result version (creation/update time and body).
func (a JournalEntry) SameResult(b JournalEntry) bool {
	return a.SameOccurrence(b) && a.CreatedAt.Equal(b.CreatedAt) &&
		a.UpdatedAt.Equal(b.UpdatedAt) && a.Result == b.Result
}

// ResultMarker builds the display-only approval result marker. The original
// summary can be shell text or other data supplied to the card; only the fixed
// tool description is safe to repeat as display metadata.
func (a JournalEntry) ResultMarker() string {
	if a.Kind == proto.IxQuestion {
		return prompts.ApprovalResultMarker(a.ID, "invalidated", "question", "")
	}
	status := a.Status
	switch {
	case status == "resolved":
		status = "applied"
	case status == "cancelled" && strings.HasSuffix(a.Result, journalRestartCancelledText):
		status = "invalidated"
	}
	summary := ""
	if a.Fingerprint != "" || a.Continuation {
		summary = journalDetachedResultSummary
	}
	return prompts.ApprovalResultMarker(a.ID, status, "approval", summary)
}

// ConsumedContinuationText is the model-facing retry instruction after a
// continuation was consumed.
func ConsumedContinuationText(id string) string {
	return cardpolicy.ConsumedContinuationText(id)
}

// UnansweredDetached reports a complete detachable occurrence that never got an
// answer and retained its decision window.
func (a JournalEntry) UnansweredDetached() bool {
	return a.Status == "" && a.Result == "" && !a.Finalized && !a.Accepted && a.Fingerprint != "" && !a.WaitingUntil.IsZero()
}

// UnansweredWaiting matches either a detached command or a durable prepared card
// retained past restart.
func (a JournalEntry) UnansweredWaiting() bool {
	return a.Status == "" && a.Result == "" && !a.Finalized && !a.Accepted && !a.WaitingUntil.IsZero()
}

// MatchesStored reports whether a stored entry describes ix's occurrence. Unlike
// the original node hook, which may refresh its display timestamp, the stored row
// and waiting journal carry the manager's canonical creation time.
func (a JournalEntry) MatchesStored(ix proto.Interaction) bool {
	return (a.WaitingUntil.IsZero() || ix.CreatedAt.Equal(a.CreatedAt)) && a.Matches(ix)
}

// CanResumeDetached reports whether the entry can rebuild the complete one-time
// detached continuation for ix.
func (a JournalEntry) CanResumeDetached(ix proto.Interaction) bool {
	return a.UnansweredDetached() && ix.Detachable && ix.Resumable && ix.Kind == proto.IxPermission &&
		ix.MachineID != "" && ix.SessionID != "" && ix.ToolName != "" && ix.ExecutionCwd != "" && len(ix.ToolInput) > 0 &&
		ix.ExpiresAt.Equal(a.WaitingUntil) && a.MatchesStored(ix)
}

// Matches reports whether the entry is the same occurrence as ix. Fingerprinted
// entries compare the canonical digest; a legacy entry with no occurrence time
// never matches a card created after its last update.
func (a JournalEntry) Matches(ix proto.Interaction) bool {
	if a.ID != ix.ID || a.MachineID != ix.MachineID || a.SessionID != ix.SessionID {
		return false
	}
	if a.Fingerprint != "" {
		fingerprint, err := commandgate.FingerprintDigest(ix)
		return err == nil && fingerprint == a.Fingerprint
	}
	if a.CreatedAt.IsZero() {
		// A legacy journal has no explicit occurrence. Never match a card created
		// after that journal's last update; older unknown occurrences fail closed.
		return !ix.CreatedAt.After(a.UpdatedAt)
	}
	return a.CreatedAt.Equal(ix.CreatedAt)
}

// JournalInteraction rebuilds the minimal interaction the journal occurrence
// represents for history finalization.
func (a JournalEntry) JournalInteraction() proto.Interaction {
	return proto.Interaction{ID: a.ID, MachineID: a.MachineID, SessionID: a.SessionID,
		Kind: proto.IxPermission, CreatedAt: a.CreatedAt, Detachable: a.Fingerprint != ""}
}

// RecoveredOutcome closes a restored card consistently with its durable journal.
// An unfinished apply is uncertain, another unfinished entry is cancelled, and an
// already recorded outcome is retained without executing it. It returns the
// history status, journal status, delivery text and whether the text is our own
// restart cancellation.
func RecoveredOutcome(a JournalEntry) (historyStatus, journalStatus, text string, restartCancelled bool) {
	journalStatus, text = a.Status, a.Result
	if text == "" {
		if journalStatus == "applying" {
			journalStatus = "failed"
			text = journalUncertainApplyText
		} else {
			journalStatus = "cancelled"
			text = journalRestartCancelledText
		}
	} else {
		// finishPrepared adds the standard result prefix when it refreshes the
		// journal. A terminal recovered entry already contains that prefix; strip
		// exactly this occurrence's own prefix so delivery reproduces it once.
		text = strings.TrimPrefix(text, cardpolicy.ApprovalResultTextWithSummary(a.ID, journalStatus, a.Summary, ""))
	}
	switch journalStatus {
	case "approved", "resolved", "denied", "covered":
		// resolvePreparedAnswer uses endStatus for history: an owner Allow=false
		// and an Always-covered Allow are both "resolved" there.
		historyStatus = "resolved"
	case "failed":
		// Preserve the live uncertain-execution status instead of conflicting with
		// it by manufacturing "cancelled" during recovery.
		historyStatus = "failed"
	case "dismissed":
		historyStatus = "dismissed"
	case "expired":
		historyStatus = "expired"
	default:
		historyStatus = "cancelled"
	}
	// A retry of our own restart cancellation keeps Cleared even after the
	// journal has its terminal delivery text. Other retained outcomes keep the
	// attribution implied by their actual terminal status; a restart must not
	// relabel an earlier expiry or owner decision as a local clear.
	restartCancelled = journalStatus == "cancelled" && text == journalRestartCancelledText
	return historyStatus, journalStatus, text, restartCancelled
}
