package memorydream

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// ProposalsKey stores the CAS-protected queue of pending and recently decided proposals.
	ProposalsKey = "assistant.memory_dream_proposals"
	// GlobalBoundariesKey stores owner-approved global outbound action boundaries with atomic undo receipts.
	GlobalBoundariesKey = "assistant.outbound_global_boundaries"
	// GlobalBoundaryEntityKey is the canonical entity key for global action-boundary proposals.
	GlobalBoundaryEntityKey = "global:action_boundary"
	// GlobalBoundaryEntityLabel is the default display label for global action-boundary proposals.
	GlobalBoundaryEntityLabel = "Global action boundaries"

	proposalsPendingCap           = 30
	proposalsDecidedCap           = 40
	globalBoundaryCap             = 16
	globalBoundaryPriorUndosLimit = 64
)

var (
	ErrProposalMissing  = errors.New("memory organization proposal not found")
	ErrProposalDecided  = errors.New("memory organization proposal has already been decided")
	ErrProposalConflict = errors.New("memory organization proposal conflicts with current state")

	proposalFallbackMu sync.Mutex
	boundaryFallbackMu sync.Mutex
)

// ProposalStore manages the CAS-protected human-confirmed proposal queue.
type ProposalStore struct{ store Store }

// ProposalsAt constructs a ProposalStore backed by store.
func ProposalsAt(store Store) ProposalStore { return ProposalStore{store: store} }

func (s ProposalStore) edit(ctx context.Context, change func(*assistantwire.MemoryDreamProposalBook) (bool, otherSetting, error)) error {
	if s.store == nil {
		return ErrUnavailable
	}
	if st, ok := s.store.(revisionStore); ok {
		for range 8 {
			var book assistantwire.MemoryDreamProposalBook
			rev, _, err := st.SettingWithRevision(ctx, ProposalsKey, &book)
			if err != nil {
				return err
			}
			write, other, err := change(&book)
			if err != nil || !write {
				return err
			}
			expect := map[string]int64{ProposalsKey: rev}
			values := map[string]any{ProposalsKey: book}
			if other.key != "" {
				values[other.key] = other.value
				if other.hasRev {
					expect[other.key] = other.rev
				}
			}
			_, saved, err := st.CompareSettingsRevisions(ctx, expect, values)
			if err != nil || saved {
				return err
			}
		}
		return ErrActive
	}

	proposalFallbackMu.Lock()
	defer proposalFallbackMu.Unlock()
	var book assistantwire.MemoryDreamProposalBook
	if _, err := s.store.Setting(ctx, ProposalsKey, &book); err != nil {
		return err
	}
	write, other, err := change(&book)
	if err != nil || !write {
		return err
	}
	if other.key != "" {
		if err := s.store.PutSetting(ctx, other.key, other.value); err != nil {
			return err
		}
	}
	return s.store.PutSetting(ctx, ProposalsKey, book)
}

func (s ProposalStore) load(ctx context.Context) (assistantwire.MemoryDreamProposalBook, error) {
	var book assistantwire.MemoryDreamProposalBook
	if s.store == nil {
		return book, ErrUnavailable
	}
	_, err := s.store.Setting(ctx, ProposalsKey, &book)
	return book, err
}

// ListPending returns all pending proposals sorted newest first.
func (s ProposalStore) ListPending(ctx context.Context) ([]assistantwire.MemoryDreamProposalRecord, error) {
	book, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	var out []assistantwire.MemoryDreamProposalRecord
	for _, rec := range book.Proposals {
		if rec.Status == assistantwire.MemoryDreamProposalStatusPending {
			out = append(out, cloneProposalRecord(rec))
		}
	}
	slices.SortStableFunc(out, func(a, b assistantwire.MemoryDreamProposalRecord) int {
		if c := cmp.Compare(b.CreatedAt, a.CreatedAt); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out, nil
}

// Get returns a copy of the stored proposal record with id.
func (s ProposalStore) Get(ctx context.Context, id assistantwire.MemoryDreamProposalID) (assistantwire.MemoryDreamProposalRecord, bool, error) {
	book, err := s.load(ctx)
	if err != nil {
		return assistantwire.MemoryDreamProposalRecord{}, false, err
	}
	for _, rec := range book.Proposals {
		if rec.ID == id {
			return cloneProposalRecord(rec), true, nil
		}
	}
	return assistantwire.MemoryDreamProposalRecord{}, false, nil
}

// UpsertPending enqueues or merges a pending proposal, deduplicating by (scope, entity_key, lang)
// for entity styles or (scope, boundary_pattern) for global boundaries, suppressing exact re-proposals
// of already-decided sent_ids, and re-validating merged style outputs before persisting.
func (s ProposalStore) UpsertPending(
	ctx context.Context,
	incoming assistantwire.MemoryDreamProposalRecord,
	validateAfter ...func(string) bool,
) (assistantwire.MemoryDreamProposalRecord, bool, error) {
	incoming.Status = assistantwire.MemoryDreamProposalStatusPending
	incoming.ApplyingRunID = ""
	if len(incoming.Pairs) == 0 {
		return assistantwire.MemoryDreamProposalRecord{}, false, nil
	}
	var validate func(string) bool
	if len(validateAfter) > 0 {
		validate = validateAfter[0]
	}
	var stored assistantwire.MemoryDreamProposalRecord
	changed := false
	err := s.edit(ctx, func(book *assistantwire.MemoryDreamProposalBook) (bool, otherSetting, error) {
		changed = false
		if proposalSentIDsAlreadyDecided(book.Proposals, incoming) {
			return false, otherSetting{}, nil
		}
		idx := findPendingProposalIndex(book.Proposals, incoming)
		if idx >= 0 {
			cur := book.Proposals[idx]
			if cur.ApplyingRunID != "" {
				// Leave an in-flight approval untouched until it settles.
				stored = cloneProposalRecord(cur)
				return false, otherSetting{}, nil
			}
			merged, okMerged := mergePendingProposal(cur, incoming, validate)
			if !okMerged || proposalsEqual(cur, merged) {
				stored = cloneProposalRecord(cur)
				return false, otherSetting{}, nil
			}
			book.Proposals[idx] = merged
			stored = cloneProposalRecord(merged)
			changed = true
			pruneProposalBook(book)
			return true, otherSetting{}, nil
		}
		rec := cloneProposalRecord(incoming)
		book.Proposals = append([]assistantwire.MemoryDreamProposalRecord{rec}, book.Proposals...)
		stored = cloneProposalRecord(rec)
		changed = true
		pruneProposalBook(book)
		return true, otherSetting{}, nil
	})
	return stored, changed, err
}

// ClaimApplying atomically locks a pending proposal to runID before any KB or global boundary write,
// preventing concurrent Approve+Reject split-brain and duplicate Approve executions.
func (s ProposalStore) ClaimApplying(
	ctx context.Context,
	id assistantwire.MemoryDreamProposalID,
	runID assistantwire.MemoryDreamOperationID,
) (assistantwire.MemoryDreamProposalRecord, error) {
	if id == "" || runID == "" {
		return assistantwire.MemoryDreamProposalRecord{}, ErrProposalConflict
	}
	var claimed assistantwire.MemoryDreamProposalRecord
	err := s.edit(ctx, func(book *assistantwire.MemoryDreamProposalBook) (bool, otherSetting, error) {
		for i := range book.Proposals {
			if book.Proposals[i].ID != id {
				continue
			}
			if book.Proposals[i].Status != assistantwire.MemoryDreamProposalStatusPending {
				return false, otherSetting{}, ErrProposalDecided
			}
			if book.Proposals[i].ApplyingRunID != "" {
				return false, otherSetting{}, ErrProposalConflict
			}
			if err := regressionApprovalAllowed(ctx, s.store, book.Proposals[i]); err != nil {
				return false, otherSetting{}, err
			}
			book.Proposals[i].ApplyingRunID = runID
			claimed = cloneProposalRecord(book.Proposals[i])
			return true, otherSetting{}, nil
		}
		return false, otherSetting{}, ErrProposalMissing
	})
	return claimed, err
}

// ReleaseApplying clears an in-flight claim owned by runID when pre-apply checks fail or an apply is abandoned.
func (s ProposalStore) ReleaseApplying(
	ctx context.Context,
	id assistantwire.MemoryDreamProposalID,
	runID assistantwire.MemoryDreamOperationID,
) error {
	if id == "" || runID == "" {
		return nil
	}
	return s.edit(ctx, func(book *assistantwire.MemoryDreamProposalBook) (bool, otherSetting, error) {
		for i := range book.Proposals {
			if book.Proposals[i].ID == id &&
				book.Proposals[i].Status == assistantwire.MemoryDreamProposalStatusPending &&
				book.Proposals[i].ApplyingRunID == runID {
				book.Proposals[i].ApplyingRunID = ""
				return true, otherSetting{}, nil
			}
		}
		return false, otherSetting{}, nil
	})
}

// SettleFromRun idempotently marks a proposal approved once runID has committed to KB or GlobalBoundaryStore,
// safe for both normal approve completion and crash recovery replay.
func (s ProposalStore) SettleFromRun(
	ctx context.Context,
	id assistantwire.MemoryDreamProposalID,
	runID assistantwire.MemoryDreamOperationID,
	decidedAt time.Time,
) (assistantwire.MemoryDreamProposalRecord, error) {
	var settled assistantwire.MemoryDreamProposalRecord
	err := s.edit(ctx, func(book *assistantwire.MemoryDreamProposalBook) (bool, otherSetting, error) {
		for i := range book.Proposals {
			if book.Proposals[i].ID != id {
				continue
			}
			cur := &book.Proposals[i]
			if cur.Status == assistantwire.MemoryDreamProposalStatusApproved && cur.AppliedRunID == runID {
				settled = cloneProposalRecord(*cur)
				return false, otherSetting{}, nil
			}
			if cur.Status != assistantwire.MemoryDreamProposalStatusPending {
				return false, otherSetting{}, ErrProposalDecided
			}
			if cur.ApplyingRunID != "" && cur.ApplyingRunID != runID {
				return false, otherSetting{}, ErrProposalConflict
			}
			cur.Status = assistantwire.MemoryDreamProposalStatusApproved
			cur.DecidedAt = decidedAt.UTC().Format(time.RFC3339)
			cur.AppliedRunID = runID
			cur.ApplyingRunID = ""
			settled = cloneProposalRecord(*cur)
			pruneProposalBook(book)
			return true, otherSetting{}, nil
		}
		return false, otherSetting{}, ErrProposalMissing
	})
	return settled, err
}

// DismissPendingForEntity removes any unclaimed pending entity_style proposals for entityKey
// (for example when the owner locks the entity's communication_style).
func (s ProposalStore) DismissPendingForEntity(ctx context.Context, entityKey string) error {
	if entityKey == "" {
		return nil
	}
	return s.edit(ctx, func(book *assistantwire.MemoryDreamProposalBook) (bool, otherSetting, error) {
		beforeLen := len(book.Proposals)
		book.Proposals = slices.DeleteFunc(book.Proposals, func(rec assistantwire.MemoryDreamProposalRecord) bool {
			return rec.Status == assistantwire.MemoryDreamProposalStatusPending &&
				rec.Scope == assistantwire.MemoryDreamProposalScopeEntityStyle &&
				rec.EntityKey == entityKey &&
				rec.ApplyingRunID == ""
		})
		return len(book.Proposals) != beforeLen, otherSetting{}, nil
	})
}

// Settle transitions an unclaimed pending proposal to approved or rejected and optionally writes an atomic
// checkpoint setting in the same CAS transaction.
func (s ProposalStore) Settle(
	ctx context.Context,
	id assistantwire.MemoryDreamProposalID,
	status assistantwire.MemoryDreamProposalStatus,
	decidedAt time.Time,
	appliedRunID assistantwire.MemoryDreamOperationID,
	checkpointKey string,
	checkpointVal any,
) (assistantwire.MemoryDreamProposalRecord, error) {
	var settled assistantwire.MemoryDreamProposalRecord
	err := s.edit(ctx, func(book *assistantwire.MemoryDreamProposalBook) (bool, otherSetting, error) {
		for i := range book.Proposals {
			if book.Proposals[i].ID != id {
				continue
			}
			if book.Proposals[i].Status != assistantwire.MemoryDreamProposalStatusPending {
				return false, otherSetting{}, ErrProposalDecided
			}
			if book.Proposals[i].ApplyingRunID != "" {
				return false, otherSetting{}, ErrProposalConflict
			}
			book.Proposals[i].Status = status
			book.Proposals[i].DecidedAt = decidedAt.UTC().Format(time.RFC3339)
			if appliedRunID != "" {
				book.Proposals[i].AppliedRunID = appliedRunID
			}
			settled = cloneProposalRecord(book.Proposals[i])
			pruneProposalBook(book)
			return true, otherSetting{key: checkpointKey, value: checkpointVal}, nil
		}
		return false, otherSetting{}, ErrProposalMissing
	})
	return settled, err
}

// GlobalBoundaryStore manages owner-approved global outbound action boundaries with atomic undo receipts.
type GlobalBoundaryStore struct{ store Store }

// GlobalBoundariesAt constructs a GlobalBoundaryStore backed by store.
func GlobalBoundariesAt(store Store) GlobalBoundaryStore { return GlobalBoundaryStore{store: store} }

func (s GlobalBoundaryStore) edit(ctx context.Context, change func(*assistantwire.MemoryDreamGlobalBoundaryBook) (bool, error)) error {
	if s.store == nil {
		return ErrUnavailable
	}
	if st, ok := s.store.(revisionStore); ok {
		for range 8 {
			var book assistantwire.MemoryDreamGlobalBoundaryBook
			rev, _, err := st.SettingWithRevision(ctx, GlobalBoundariesKey, &book)
			if err != nil {
				return err
			}
			write, err := change(&book)
			if err != nil || !write {
				return err
			}
			_, saved, err := st.CompareSettingsRevisions(ctx, map[string]int64{GlobalBoundariesKey: rev}, map[string]any{GlobalBoundariesKey: book})
			if err != nil || saved {
				return err
			}
		}
		return ErrActive
	}

	boundaryFallbackMu.Lock()
	defer boundaryFallbackMu.Unlock()
	var book assistantwire.MemoryDreamGlobalBoundaryBook
	if _, err := s.store.Setting(ctx, GlobalBoundariesKey, &book); err != nil {
		return err
	}
	write, err := change(&book)
	if err != nil || !write {
		return err
	}
	return s.store.PutSetting(ctx, GlobalBoundariesKey, book)
}

func (s GlobalBoundaryStore) load(ctx context.Context) (assistantwire.MemoryDreamGlobalBoundaryBook, error) {
	var book assistantwire.MemoryDreamGlobalBoundaryBook
	if s.store == nil {
		return book, ErrUnavailable
	}
	_, err := s.store.Setting(ctx, GlobalBoundariesKey, &book)
	return book, err
}

// CurrentGuidance returns the currently active guidance for pattern, or "" when none is active.
func (s GlobalBoundaryStore) CurrentGuidance(ctx context.Context, pattern assistantwire.MemoryDreamBoundaryPattern) (string, error) {
	book, err := s.load(ctx)
	if err != nil {
		return "", err
	}
	for _, entry := range book.Entries {
		if entry.Pattern == pattern {
			return entry.Guidance, nil
		}
	}
	return "", nil
}

// ActiveGuidance returns all owner-approved active global boundary rules sorted deterministically
// by pattern. Rules are persisted in GlobalBoundariesKey ready for outbound prompt and boundary consumers.
func (s GlobalBoundaryStore) ActiveGuidance(ctx context.Context) ([]string, error) {
	book, err := s.load(ctx)
	if err != nil {
		return nil, err
	}
	var entries []assistantwire.MemoryDreamGlobalBoundaryEntry
	for _, e := range book.Entries {
		if strings.TrimSpace(e.Guidance) != "" {
			entries = append(entries, e)
		}
	}
	slices.SortFunc(entries, func(a, b assistantwire.MemoryDreamGlobalBoundaryEntry) int {
		return cmp.Compare(a.Pattern, b.Pattern)
	})
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Guidance)
	}
	return out, nil
}

// Apply atomically records an owner-approved global boundary preference with an idempotent opID receipt.
func (s GlobalBoundaryStore) Apply(
	ctx context.Context,
	pattern assistantwire.MemoryDreamBoundaryPattern,
	opID assistantwire.MemoryDreamOperationID,
	before, after string,
	now time.Time,
) (WriteState, error) {
	if !pattern.Valid() || opID == "" || strings.TrimSpace(after) == "" {
		return Conflict, nil
	}
	state := Conflict
	err := s.edit(ctx, func(book *assistantwire.MemoryDreamGlobalBoundaryBook) (bool, error) {
		for i := range book.Entries {
			if book.Entries[i].Pattern != pattern {
				continue
			}
			cur := &book.Entries[i]
			if cur.OperationID == opID {
				if cur.Undone {
					if cur.Guidance == before && cur.PriorGuidance == after {
						state = Undone
					} else {
						state = Conflict
					}
				} else if cur.Guidance == after {
					state = Applied
				} else {
					state = Conflict
				}
				return false, nil
			}
			if prior, ok := findBoundaryPriorUndo(cur.PriorUndos, opID); ok {
				if prior.Before == before && prior.After == after {
					state = Undone
				} else {
					state = Conflict
				}
				return false, nil
			}
			if cur.Guidance != before {
				state = Conflict
				return false, nil
			}
			if cur.Undone && cur.OperationID != "" && cur.OperationID != opID {
				cur.PriorUndos = appendBoundaryPriorUndo(cur.PriorUndos, assistantwire.MemoryDreamGlobalBoundaryPriorUndo{
					OperationID: cur.OperationID,
					Before:      cur.Guidance,
					After:       cur.PriorGuidance,
				})
			}
			cur.PriorGuidance = before
			cur.Guidance = after
			cur.OperationID = opID
			cur.UpdatedAt = now.UTC()
			cur.Undone = false
			state = Applied
			return true, nil
		}
		if before != "" {
			state = Conflict
			return false, nil
		}
		book.Entries = append(book.Entries, assistantwire.MemoryDreamGlobalBoundaryEntry{
			Pattern:       pattern,
			Guidance:      after,
			PriorGuidance: before,
			OperationID:   opID,
			UpdatedAt:     now.UTC(),
		})
		if len(book.Entries) > globalBoundaryCap {
			book.Entries = book.Entries[len(book.Entries)-globalBoundaryCap:]
		}
		state = Applied
		return true, nil
	})
	return state, err
}

// Receipt checks whether opID was applied or undone for pattern during crash recovery.
func (s GlobalBoundaryStore) Receipt(
	ctx context.Context,
	pattern assistantwire.MemoryDreamBoundaryPattern,
	opID assistantwire.MemoryDreamOperationID,
) (WriteState, error) {
	book, err := s.load(ctx)
	if err != nil {
		return Missing, err
	}
	for _, entry := range book.Entries {
		if entry.Pattern != pattern {
			continue
		}
		if entry.OperationID == opID {
			if entry.Undone {
				return Undone, nil
			}
			return Applied, nil
		}
		if _, ok := findBoundaryPriorUndo(entry.PriorUndos, opID); ok {
			return Undone, nil
		}
	}
	return Missing, nil
}

// Undo atomically reverts an applied global boundary change when its receipt matches opID and current value matches after.
func (s GlobalBoundaryStore) Undo(
	ctx context.Context,
	pattern assistantwire.MemoryDreamBoundaryPattern,
	opID assistantwire.MemoryDreamOperationID,
	before, after string,
) (WriteState, error) {
	state := Missing
	err := s.edit(ctx, func(book *assistantwire.MemoryDreamGlobalBoundaryBook) (bool, error) {
		for i := range book.Entries {
			if book.Entries[i].Pattern != pattern {
				continue
			}
			cur := &book.Entries[i]
			if cur.OperationID != opID {
				if prior, ok := findBoundaryPriorUndo(cur.PriorUndos, opID); ok {
					if prior.Before == before && prior.After == after {
						state = Undone
					} else {
						state = Conflict
					}
					return false, nil
				}
				state = Conflict
				return false, nil
			}
			if cur.Undone {
				if cur.Guidance == before && cur.PriorGuidance == after {
					state = Undone
				} else {
					state = Conflict
				}
				return false, nil
			}
			if cur.Guidance != after {
				state = Conflict
				return false, nil
			}
			// Preserve the undone "after" value in PriorGuidance while restoring Guidance to before,
			// so a later superseding Apply can record {Before: before, After: after} in PriorUndos.
			cur.PriorGuidance = after
			cur.Guidance = before
			cur.Undone = true
			state = Undone
			return true, nil
		}
		state = Missing
		return false, nil
	})
	return state, err
}

func findBoundaryPriorUndo(list []assistantwire.MemoryDreamGlobalBoundaryPriorUndo, opID assistantwire.MemoryDreamOperationID) (assistantwire.MemoryDreamGlobalBoundaryPriorUndo, bool) {
	for _, item := range list {
		if item.OperationID == opID {
			return item, true
		}
	}
	return assistantwire.MemoryDreamGlobalBoundaryPriorUndo{}, false
}

func appendBoundaryPriorUndo(list []assistantwire.MemoryDreamGlobalBoundaryPriorUndo, item assistantwire.MemoryDreamGlobalBoundaryPriorUndo) []assistantwire.MemoryDreamGlobalBoundaryPriorUndo {
	list = append(list, item)
	if excess := len(list) - globalBoundaryPriorUndosLimit; excess > 0 {
		list = list[excess:]
	}
	return list
}

// FilterProposalSourcesOnly filters each proposal's source links through current conversation visibility
// (intended to run outside the conversation write guard's read side) and returns the referenced session IDs per proposal
// for the subsequent deleted-conversation tombstone check.
func FilterProposalSourcesOnly(
	proposals []assistantwire.MemoryDreamProposal,
	manager string,
	visible func(string, string) bool,
) [][]string {
	visCache := map[string]bool{}
	refs := make([][]string, len(proposals))
	for i := range proposals {
		if proposals[i].Pairs == nil {
			proposals[i].Pairs = []assistantwire.MemoryDreamFewShotPair{}
		}
		if len(proposals[i].Sources) == 0 {
			continue
		}
		filtered := make([]assistantwire.MemoryDreamSource, 0, len(proposals[i].Sources))
		for _, src := range proposals[i].Sources {
			machine, session, item, ok := sourceConversation(src, manager)
			if !ok || item != "" {
				continue
			}
			refs[i] = append(refs[i], session)
			vKey := machine + "\x00" + session
			allowed, found := visCache[vKey]
			if !found {
				allowed = visible == nil || visible(machine, session)
				visCache[vKey] = allowed
			}
			if allowed {
				filtered = append(filtered, src)
			}
		}
		proposals[i].Sources = filtered
	}
	return refs
}

// DropDeletedProposals checks referenced source conversations under the conversation write guard's read side and
// drops any pending proposal derived from a deleted conversation so deleted text is never exposed.
func DropDeletedProposals(
	proposals []assistantwire.MemoryDreamProposal,
	refs [][]string,
	deleted func(string) (bool, error),
) ([]assistantwire.MemoryDreamProposal, error) {
	if len(proposals) == 0 || deleted == nil {
		return proposals, nil
	}
	delCache := map[string]bool{}
	kept := make([]assistantwire.MemoryDreamProposal, 0, len(proposals))
	for i, prop := range proposals {
		hasDeleted := false
		if i < len(refs) {
			for _, session := range refs[i] {
				removed, found := delCache[session]
				if !found {
					var err error
					removed, err = deleted(session)
					if err != nil {
						return nil, err
					}
					delCache[session] = removed
				}
				if removed {
					hasDeleted = true
					break
				}
			}
		}
		if !hasDeleted {
			kept = append(kept, prop)
		}
	}
	return kept, nil
}

func proposalDedupMatch(a, b assistantwire.MemoryDreamProposalRecord) bool {
	if a.Scope != b.Scope {
		return false
	}
	if a.Scope == assistantwire.MemoryDreamProposalScopeGlobalBoundary {
		return a.BoundaryPattern != "" && a.BoundaryPattern == b.BoundaryPattern
	}
	return a.EntityKey == b.EntityKey && a.Lang == b.Lang
}

func findPendingProposalIndex(list []assistantwire.MemoryDreamProposalRecord, target assistantwire.MemoryDreamProposalRecord) int {
	for i, item := range list {
		if item.Status == assistantwire.MemoryDreamProposalStatusPending && proposalDedupMatch(item, target) {
			return i
		}
	}
	return -1
}

func proposalSentIDsAlreadyDecided(list []assistantwire.MemoryDreamProposalRecord, incoming assistantwire.MemoryDreamProposalRecord) bool {
	if len(incoming.SentIds) == 0 {
		return false
	}
	decided := map[int64]bool{}
	for _, item := range list {
		if item.Status == assistantwire.MemoryDreamProposalStatusPending || !proposalDedupMatch(item, incoming) {
			continue
		}
		for _, id := range item.SentIds {
			decided[id] = true
		}
	}
	if len(decided) == 0 {
		return false
	}
	for _, id := range incoming.SentIds {
		if !decided[id] {
			return false
		}
	}
	return true
}

func mergePendingProposal(
	cur, incoming assistantwire.MemoryDreamProposalRecord,
	validateAfter func(string) bool,
) (assistantwire.MemoryDreamProposalRecord, bool) {
	merged := cloneProposalRecord(cur)
	merged.EntityLabel = firstNonEmpty(incoming.EntityLabel, merged.EntityLabel)
	merged.Before = incoming.Before
	merged.StyleRevision = firstNonEmpty(incoming.StyleRevision, merged.StyleRevision)
	if incoming.MaxRowID > merged.MaxRowID {
		merged.MaxRowID = incoming.MaxRowID
	}
	if incoming.OldestScannedID > 0 {
		merged.OldestScannedID = incoming.OldestScannedID
	}
	if !incoming.Cutoff.IsZero() {
		merged.Cutoff = incoming.Cutoff
	}
	merged.SentIds = mergeSortedInt64(merged.SentIds, incoming.SentIds)
	merged.Sources = mergeProposalSources(merged.Sources, incoming.Sources)
	merged.ExtraAliases = mergeUniqueStrings(merged.ExtraAliases, incoming.ExtraAliases)

	if merged.Scope == assistantwire.MemoryDreamProposalScopeEntityStyle {
		pairs, formatted := outboundvoice.MergeAndFormatFewShotPairs(
			outboundvoice.ParseFewShotStyle(merged.Before),
			append(slices.Clone(merged.Pairs), incoming.Pairs...),
		)
		cleanAfter := kb.SanitizeCommunicationStyle(formatted)
		if len(pairs) == 0 || cleanAfter == "" || cleanAfter != formatted || cleanAfter == merged.Before {
			return assistantwire.MemoryDreamProposalRecord{}, false
		}
		if validateAfter != nil && !validateAfter(cleanAfter) {
			return assistantwire.MemoryDreamProposalRecord{}, false
		}
		merged.Pairs = pairs
		merged.After = cleanAfter
		merged.Summary = FormatEntityStyleSummary(merged.EntityLabel, merged.Lang, len(merged.Pairs))
	} else {
		pairs, _ := outboundvoice.MergeAndFormatFewShotPairs(merged.Pairs, incoming.Pairs)
		if len(pairs) == 0 {
			return assistantwire.MemoryDreamProposalRecord{}, false
		}
		merged.Pairs = pairs
		merged.After = firstNonEmpty(incoming.After, merged.After)
		merged.Summary = firstNonEmpty(incoming.Summary, merged.Summary)
	}
	return merged, true
}

func pruneProposalBook(book *assistantwire.MemoryDreamProposalBook) {
	if book == nil {
		return
	}
	var pending, decided []assistantwire.MemoryDreamProposalRecord
	for _, rec := range book.Proposals {
		if rec.Status == assistantwire.MemoryDreamProposalStatusPending {
			pending = append(pending, rec)
		} else {
			decided = append(decided, rec)
		}
	}
	if len(pending) <= proposalsPendingCap && len(decided) <= proposalsDecidedCap {
		return
	}
	if len(pending) > proposalsPendingCap {
		pending = pending[:proposalsPendingCap]
	}
	if len(decided) > proposalsDecidedCap {
		decided = decided[:proposalsDecidedCap]
	}
	book.Proposals = append(pending, decided...)
}

func cloneProposalRecord(rec assistantwire.MemoryDreamProposalRecord) assistantwire.MemoryDreamProposalRecord {
	out := rec
	if rec.Pairs == nil {
		out.Pairs = []assistantwire.MemoryDreamFewShotPair{}
	} else {
		out.Pairs = slices.Clone(rec.Pairs)
	}
	out.Sources = slices.Clone(rec.Sources)
	out.SentIds = slices.Clone(rec.SentIds)
	out.ExtraAliases = slices.Clone(rec.ExtraAliases)
	return out
}

func proposalsEqual(a, b assistantwire.MemoryDreamProposalRecord) bool {
	return a.ID == b.ID &&
		a.Status == b.Status &&
		a.ApplyingRunID == b.ApplyingRunID &&
		a.Before == b.Before &&
		a.After == b.After &&
		a.Summary == b.Summary &&
		a.StyleRevision == b.StyleRevision &&
		a.MaxRowID == b.MaxRowID &&
		slices.Equal(a.Pairs, b.Pairs) &&
		slices.Equal(a.Sources, b.Sources) &&
		slices.Equal(a.SentIds, b.SentIds)
}

func mergeSortedInt64(a, b []int64) []int64 {
	out := append(slices.Clone(a), b...)
	slices.Sort(out)
	return slices.Compact(out)
}

func mergeProposalSources(a, b []assistantwire.MemoryDreamSource) []assistantwire.MemoryDreamSource {
	seen := make(map[string]bool, len(a)+len(b))
	out := make([]assistantwire.MemoryDreamSource, 0, len(a)+len(b))
	for _, list := range [][]assistantwire.MemoryDreamSource{a, b} {
		for _, s := range list {
			if s.Href == "" || seen[s.Href] {
				continue
			}
			seen[s.Href] = true
			out = append(out, s)
		}
	}
	return out
}

func mergeUniqueStrings(a, b []string) []string {
	out := append(slices.Clone(a), b...)
	slices.Sort(out)
	return slices.Compact(out)
}

func firstNonEmpty(a, b string) string {
	if strings.TrimSpace(a) != "" {
		return a
	}
	return b
}

// BuildAppliedRun constructs the wire MemoryDreamRun view for an approved proposal run.
func BuildAppliedRun(run Run, change Change, finishedAt time.Time) *assistantwire.MemoryDreamRun {
	return &assistantwire.MemoryDreamRun{
		ID:         run.ID,
		Kind:       run.Kind,
		State:      assistantwire.MemoryDreamStateChanged,
		StartedAt:  run.StartedAt.UTC().Format(time.RFC3339),
		FinishedAt: finishedAt.UTC().Format(time.RFC3339),
		Change: &assistantwire.MemoryDreamChange{
			Before:  change.Before,
			After:   change.After,
			Summary: change.Summary,
			Sources: change.Sources,
			Undo:    assistantwire.MemoryDreamUndoAvailable,
		},
	}
}

// BuildRegressionCase constructs a privacy-checked anonymized regression case from a fact/polarity fix edit.
func BuildRegressionCase(
	sentID int64,
	before, after string,
	lang assistantwire.MemoryDreamProposalLang,
	originKind assistantwire.MemoryDreamRegressionOriginKind,
	editReason proto.VoiceLintEditReason,
	codes []string,
	now time.Time,
) (assistantwire.MemoryDreamRegressionCase, bool) {
	bMask, okB := outboundvoice.AnonymizeDreamText(before)
	aMask, okA := outboundvoice.AnonymizeDreamText(after)
	if !okB || !okA || bMask == aMask || kb.PrivateProfileLine(bMask) || kb.PrivateProfileLine(aMask) {
		return assistantwire.MemoryDreamRegressionCase{}, false
	}
	return assistantwire.MemoryDreamRegressionCase{
		ID:             assistantwire.MemoryDreamRegressionID(fmt.Sprintf("reg-%d", sentID)),
		Lang:           lang,
		OriginKind:     originKind,
		EditReason:     ToRegressionEditReason(editReason),
		HardBlockCodes: codes,
		BeforeMasked:   outboundvoice.ClipDreamRegressionText(bMask),
		AfterMasked:    outboundvoice.ClipDreamRegressionText(aMask),
		RecordedAt:     now.UTC().Format(time.RFC3339),
	}, true
}

// FormatEntityStyleSummary formats a concise summary for an entity style proposal.
func FormatEntityStyleSummary(label string, lang assistantwire.MemoryDreamProposalLang, pairCount int) string {
	noun := "examples"
	if pairCount == 1 {
		noun = "example"
	}
	return fmt.Sprintf("%d compact tone %s for %s (%s)", pairCount, noun, label, strings.ToUpper(string(lang)))
}

// ProposalEntityKind converts a KB entity kind into the closed proposal entity kind enum.
func ProposalEntityKind(k assistantwire.MemoryDreamStyleEntityKind) assistantwire.MemoryDreamProposalEntityKind {
	if k == assistantwire.MemoryDreamStylePerson {
		return assistantwire.MemoryDreamProposalEntityKindPeople
	}
	return assistantwire.MemoryDreamProposalEntityKindChats
}

// ToRegressionOriginKind maps a connector SentOriginKind to the closed regression origin enum.
func ToRegressionOriginKind(k connectorwire.SentOriginKind) assistantwire.MemoryDreamRegressionOriginKind {
	switch k {
	case connectorwire.SentOriginMain:
		return assistantwire.MemoryDreamRegressionOriginKindMain
	case connectorwire.SentOriginLeader:
		return assistantwire.MemoryDreamRegressionOriginKindLeader
	case connectorwire.SentOriginInboxAgent:
		return assistantwire.MemoryDreamRegressionOriginKindInboxAgent
	case connectorwire.SentOriginDesktop:
		return assistantwire.MemoryDreamRegressionOriginKindDesktop
	case connectorwire.SentOriginAPI:
		return assistantwire.MemoryDreamRegressionOriginKindAPI
	default:
		return assistantwire.MemoryDreamRegressionOriginKindUnknown
	}
}

// ToRegressionEditReason maps a VoiceLintEditReason to the closed regression edit-reason enum.
func ToRegressionEditReason(r proto.VoiceLintEditReason) assistantwire.MemoryDreamRegressionEditReason {
	switch r {
	case proto.VoiceLintEditReasonTooLong:
		return assistantwire.MemoryDreamRegressionEditReasonTooLong
	case proto.VoiceLintEditReasonTone:
		return assistantwire.MemoryDreamRegressionEditReasonTone
	case proto.VoiceLintEditReasonFactError:
		return assistantwire.MemoryDreamRegressionEditReasonFactError
	case proto.VoiceLintEditReasonOverstepped:
		return assistantwire.MemoryDreamRegressionEditReasonOverstepped
	case proto.VoiceLintEditReasonOther:
		return assistantwire.MemoryDreamRegressionEditReasonOther
	default:
		return ""
	}
}

// RejectProposal atomically validates unclaimed pending status, merges the language- or pattern-partitioned
// style watermark via multi-key CAS, and settles the proposal as rejected.
func RejectProposal(
	ctx context.Context,
	st Store,
	styleProgressKey string,
	id assistantwire.MemoryDreamProposalID,
	now time.Time,
) (assistantwire.MemoryDreamProposalDecisionResponse, error) {
	ps := ProposalsAt(st)
	var settled assistantwire.MemoryDreamProposalRecord
	err := ps.edit(ctx, func(book *assistantwire.MemoryDreamProposalBook) (bool, otherSetting, error) {
		for i := range book.Proposals {
			if book.Proposals[i].ID != id {
				continue
			}
			cur := &book.Proposals[i]
			if cur.Status != assistantwire.MemoryDreamProposalStatusPending {
				return false, otherSetting{}, ErrProposalDecided
			}
			if cur.ApplyingRunID != "" {
				return false, otherSetting{}, ErrProposalConflict
			}
			wmKey := StyleLangWatermarkKey(cur.EntityKey, cur.Lang)
			if cur.Scope == assistantwire.MemoryDreamProposalScopeGlobalBoundary {
				wmKey = GlobalBoundaryWatermarkKey(cur.BoundaryPattern)
			}
			var progress StyleProgress
			var other otherSetting
			if revSt, ok := st.(revisionStore); ok {
				styleRev, _, err := revSt.SettingWithRevision(ctx, styleProgressKey, &progress)
				if err != nil {
					return false, otherSetting{}, err
				}
				SetStyleWatermark(&progress, wmKey, cur.MaxRowID, now.UTC(), cur.OldestScannedID, cur.Cutoff)
				other = otherSetting{key: styleProgressKey, value: progress, hasRev: true, rev: styleRev}
			} else {
				if _, err := st.Setting(ctx, styleProgressKey, &progress); err != nil {
					return false, otherSetting{}, err
				}
				SetStyleWatermark(&progress, wmKey, cur.MaxRowID, now.UTC(), cur.OldestScannedID, cur.Cutoff)
				other = otherSetting{key: styleProgressKey, value: progress}
			}
			cur.Status = assistantwire.MemoryDreamProposalStatusRejected
			cur.DecidedAt = now.UTC().Format(time.RFC3339)
			settled = cloneProposalRecord(*cur)
			pruneProposalBook(book)
			return true, other, nil
		}
		return false, otherSetting{}, ErrProposalMissing
	})
	if err != nil {
		return assistantwire.MemoryDreamProposalDecisionResponse{}, err
	}
	return assistantwire.MemoryDreamProposalDecisionResponse{Proposal: settled.MemoryDreamProposal}, nil
}

// ApproveGlobalBoundary applies a claimed pending global_boundary proposal via Journal + GlobalBoundaryStore atomically.
func ApproveGlobalBoundary(
	ctx context.Context,
	st Store,
	rec assistantwire.MemoryDreamProposalRecord,
	runID assistantwire.MemoryDreamOperationID,
	now time.Time,
	beginRun func(context.Context, assistantwire.MemoryDreamOperationID) (Run, error),
	prepareChange func(context.Context, Run, Change) error,
	finishRun func(context.Context, Run, assistantwire.MemoryDreamState, assistantwire.MemoryDreamReason) error,
) (assistantwire.MemoryDreamProposalDecisionResponse, error) {
	ps := ProposalsAt(st)
	release := func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_ = ps.ReleaseApplying(rctx, rec.ID, runID)
	}
	if !rec.BoundaryPattern.Valid() || strings.TrimSpace(rec.After) == "" {
		release()
		return assistantwire.MemoryDreamProposalDecisionResponse{}, ErrProposalConflict
	}
	bs := GlobalBoundariesAt(st)
	cur, err := bs.CurrentGuidance(ctx, rec.BoundaryPattern)
	if err != nil {
		release()
		return assistantwire.MemoryDreamProposalDecisionResponse{}, err
	}
	if cur != rec.Before {
		release()
		return assistantwire.MemoryDreamProposalDecisionResponse{}, ErrProposalConflict
	}
	run, err := beginRun(ctx, runID)
	if err != nil {
		release()
		if errors.Is(err, ErrActive) {
			return assistantwire.MemoryDreamProposalDecisionResponse{}, ErrProposalConflict
		}
		return assistantwire.MemoryDreamProposalDecisionResponse{}, err
	}
	change := Change{
		Before: cur, After: rec.After, Summary: rec.Summary, Sources: rec.Sources,
		BoundaryPattern:   rec.BoundaryPattern,
		ProposalID:        rec.ID,
		StyleWatermarkKey: GlobalBoundaryWatermarkKey(rec.BoundaryPattern),
		StyleWatermark:    rec.MaxRowID, StyleOldestID: rec.OldestScannedID, StyleCutoff: rec.Cutoff,
	}
	if err := prepareChange(ctx, run, change); err != nil {
		_ = finishRun(ctx, run, assistantwire.MemoryDreamStateFailed, assistantwire.MemoryDreamReasonInterrupted)
		release()
		return assistantwire.MemoryDreamProposalDecisionResponse{}, err
	}
	run.Change = &change
	state, err := bs.Apply(ctx, rec.BoundaryPattern, run.ID, cur, rec.After, now.UTC())
	if err != nil {
		// Leave active run and ApplyingRunID for crash recovery to reconcile the receipt.
		return assistantwire.MemoryDreamProposalDecisionResponse{}, err
	}
	if state != Applied {
		_ = finishRun(ctx, run, assistantwire.MemoryDreamStateFailed, assistantwire.MemoryDreamReasonInterrupted)
		release()
		return assistantwire.MemoryDreamProposalDecisionResponse{}, ErrProposalConflict
	}
	if err := finishRun(ctx, run, assistantwire.MemoryDreamStateChanged, ""); err != nil {
		return assistantwire.MemoryDreamProposalDecisionResponse{}, err
	}
	settled, err := ps.SettleFromRun(ctx, rec.ID, run.ID, now.UTC())
	if err != nil {
		return assistantwire.MemoryDreamProposalDecisionResponse{}, err
	}
	return assistantwire.MemoryDreamProposalDecisionResponse{
		Proposal:   settled.MemoryDreamProposal,
		AppliedRun: BuildAppliedRun(run, change, now.UTC()),
	}, nil
}

// ApproveEntityStyle runs the atomic Journal + KB apply + watermark + settle sequence for a claimed entity_style proposal.
func ApproveEntityStyle(
	ctx context.Context,
	st Store,
	rec assistantwire.MemoryDreamProposalRecord,
	runID assistantwire.MemoryDreamOperationID,
	now time.Time,
	styleKind assistantwire.MemoryDreamStyleEntityKind,
	styleID, before, after, revision string,
	beginRun func(context.Context, assistantwire.MemoryDreamOperationID) (Run, error),
	prepareChange func(context.Context, Run, Change) error,
	applyKB func(context.Context, assistantwire.MemoryDreamOperationID, Change) (bool, error),
	finishRun func(context.Context, Run, assistantwire.MemoryDreamState, assistantwire.MemoryDreamReason) error,
) (assistantwire.MemoryDreamProposalDecisionResponse, error) {
	ps := ProposalsAt(st)
	release := func() {
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		_ = ps.ReleaseApplying(rctx, rec.ID, runID)
	}
	run, err := beginRun(ctx, runID)
	if err != nil {
		release()
		if errors.Is(err, ErrActive) {
			return assistantwire.MemoryDreamProposalDecisionResponse{}, ErrProposalConflict
		}
		return assistantwire.MemoryDreamProposalDecisionResponse{}, err
	}
	change := Change{
		Before: before, After: after, Summary: rec.Summary, Sources: rec.Sources,
		StyleKind: styleKind, StyleID: assistantwire.MemoryDreamStyleEntityID(styleID), StyleRevision: revision,
		ProposalID:        rec.ID,
		StyleWatermarkKey: StyleLangWatermarkKey(rec.EntityKey, rec.Lang),
		StyleWatermark:    rec.MaxRowID, StyleOldestID: rec.OldestScannedID, StyleCutoff: rec.Cutoff,
	}
	if err := prepareChange(ctx, run, change); err != nil {
		_ = finishRun(ctx, run, assistantwire.MemoryDreamStateFailed, assistantwire.MemoryDreamReasonInterrupted)
		release()
		return assistantwire.MemoryDreamProposalDecisionResponse{}, err
	}
	run.Change = &change
	applied, err := applyKB(ctx, run.ID, change)
	if err != nil {
		// Leave active journal run and ApplyingRunID for crash recovery to reconcile the KB receipt.
		return assistantwire.MemoryDreamProposalDecisionResponse{}, err
	}
	if !applied {
		_ = finishRun(ctx, run, assistantwire.MemoryDreamStateFailed, assistantwire.MemoryDreamReasonInterrupted)
		release()
		return assistantwire.MemoryDreamProposalDecisionResponse{}, ErrProposalConflict
	}
	if err := finishRun(ctx, run, assistantwire.MemoryDreamStateChanged, ""); err != nil {
		return assistantwire.MemoryDreamProposalDecisionResponse{}, err
	}
	settled, err := ps.SettleFromRun(ctx, rec.ID, run.ID, now.UTC())
	if err != nil {
		return assistantwire.MemoryDreamProposalDecisionResponse{}, err
	}
	return assistantwire.MemoryDreamProposalDecisionResponse{
		Proposal:   settled.MemoryDreamProposal,
		AppliedRun: BuildAppliedRun(run, change, now.UTC()),
	}, nil
}

// EnqueueGlobalBoundary checks active global boundaries, anonymizes pairs, and upserts a deduplicated pending proposal.
// When the boundary guidance is already active, advanceWM is true so the caller can CAS-advance the pattern watermark.
func EnqueueGlobalBoundary(
	ctx context.Context,
	st Store,
	pattern assistantwire.MemoryDreamBoundaryPattern,
	lang assistantwire.MemoryDreamProposalLang,
	rawPairs []assistantwire.MemoryDreamFewShotPair,
	sentIDs []int64,
	sources []assistantwire.MemoryDreamSource,
	maxRowID, oldestScannedID int64,
	cutoff, now time.Time,
	nonce string,
) (changed bool, advanceWM bool, err error) {
	guidance := outboundvoice.GlobalBoundaryGuidance(pattern)
	curGuidance, err := GlobalBoundariesAt(st).CurrentGuidance(ctx, pattern)
	if err != nil {
		return false, false, err
	}
	if curGuidance == guidance {
		return true, true, nil
	}
	var incoming []assistantwire.MemoryDreamFewShotPair
	for _, rp := range rawPairs {
		pair, ok := outboundvoice.BuildAnonymizedFewShotPair(rp.Before, rp.After)
		if !ok || kb.PrivateProfileLine(pair.Before) || kb.PrivateProfileLine(pair.After) {
			continue
		}
		incoming = append(incoming, pair)
	}
	if len(incoming) == 0 || len(sources) == 0 {
		return false, false, nil
	}
	pairs, _ := outboundvoice.MergeAndFormatFewShotPairs(nil, incoming)
	if len(pairs) == 0 {
		return false, false, nil
	}
	rec := assistantwire.MemoryDreamProposalRecord{
		MemoryDreamProposal: assistantwire.MemoryDreamProposal{
			ID:              assistantwire.MemoryDreamProposalID(fmt.Sprintf("%013d-%s", now.UTC().UnixMilli(), nonce)),
			Scope:           assistantwire.MemoryDreamProposalScopeGlobalBoundary,
			Status:          assistantwire.MemoryDreamProposalStatusPending,
			EntityKey:       GlobalBoundaryEntityKey,
			EntityLabel:     GlobalBoundaryEntityLabel,
			EntityKind:      assistantwire.MemoryDreamProposalEntityKindGlobal,
			Lang:            lang,
			BoundaryPattern: pattern,
			Before:          curGuidance,
			After:           guidance,
			Pairs:           pairs,
			Summary:         outboundvoice.GlobalBoundarySummary(pattern),
			Sources:         sources,
			SentIds:         sentIDs,
			CreatedAt:       now.UTC().Format(time.RFC3339),
		},
		MaxRowID:        maxRowID,
		OldestScannedID: oldestScannedID,
		Cutoff:          cutoff,
	}
	_, changed, err = ProposalsAt(st).UpsertPending(ctx, rec)
	return changed, false, err
}

// ReconcileClaimedProposals resolves any pending proposals left with an ApplyingRunID after a crash
// between Journal completion and proposal settlement, or between ClaimApplying and Journal.BeginWithID.
func ReconcileClaimedProposals(ctx context.Context, st Store, now time.Time, staleAfter time.Duration) error {
	return reconcileClaimedProposals(ctx, st, now, staleAfter, nil)
}

func reconcileClaimedProposals(ctx context.Context, st Store, now time.Time, staleAfter time.Duration, skipRun func(assistantwire.MemoryDreamOperationID) bool) error {
	if st == nil {
		return nil
	}
	ps := ProposalsAt(st)
	pending, err := ps.ListPending(ctx)
	if err != nil || len(pending) == 0 {
		return err
	}
	var claimed []assistantwire.MemoryDreamProposalRecord
	for _, rec := range pending {
		if rec.ApplyingRunID != "" {
			claimed = append(claimed, rec)
		}
	}
	if len(claimed) == 0 {
		return nil
	}
	b, err := At(st).load(ctx)
	if err != nil {
		return err
	}
	historyByID := make(map[assistantwire.MemoryDreamOperationID]Entry, len(b.History))
	for _, h := range b.History {
		historyByID[h.ID] = h
	}
	for _, rec := range claimed {
		if (b.Active != nil && b.Active.ID == rec.ApplyingRunID) || (skipRun != nil && skipRun(rec.ApplyingRunID)) {
			continue
		}
		if entry, ok := historyByID[rec.ApplyingRunID]; ok {
			if entry.State == assistantwire.MemoryDreamStateChanged {
				finishedAt := entry.FinishedAt
				if finishedAt.IsZero() {
					finishedAt = now.UTC()
				}
				if _, err := ps.SettleFromRun(ctx, rec.ID, rec.ApplyingRunID, finishedAt); err != nil &&
					!errors.Is(err, ErrProposalDecided) && !errors.Is(err, ErrProposalMissing) {
					return err
				}
			} else {
				if err := ps.ReleaseApplying(ctx, rec.ID, rec.ApplyingRunID); err != nil {
					return err
				}
			}
			continue
		}
		if startedAt, ok := parseOperationIDTime(rec.ApplyingRunID); !ok || now.Sub(startedAt) >= staleAfter {
			if err := ps.ReleaseApplying(ctx, rec.ID, rec.ApplyingRunID); err != nil {
				return err
			}
		}
	}
	return nil
}

func parseOperationIDTime(id assistantwire.MemoryDreamOperationID) (time.Time, bool) {
	prefix, _, ok := strings.Cut(string(id), "-")
	if !ok || len(prefix) != 13 {
		return time.Time{}, false
	}
	var ms int64
	for i := range len(prefix) {
		c := prefix[i]
		if c < '0' || c > '9' {
			return time.Time{}, false
		}
		ms = ms*10 + int64(c-'0')
	}
	return time.UnixMilli(ms).UTC(), true
}

// BuildEntityStyleProposal validates, anonymizes, merges, and formats an entity_style proposal record.
func BuildEntityStyleProposal(
	entityKey, entityLabel string,
	kind assistantwire.MemoryDreamStyleEntityKind,
	entityID string,
	currentStyle, revision string,
	lang assistantwire.MemoryDreamProposalLang,
	rawPairs []assistantwire.MemoryDreamFewShotPair,
	sentIDs []int64,
	sources []assistantwire.MemoryDreamSource,
	seedSource, seedConv, seedContact string,
	allowPerson bool,
	extraAliases []string,
	maxRowID, oldestScannedID int64,
	cutoff, now time.Time,
	nonce string,
	minEdits int,
	allowWrite func(string) bool,
) (assistantwire.MemoryDreamProposalRecord, bool) {
	var incoming []assistantwire.MemoryDreamFewShotPair
	var keptIDs []int64
	for i, rp := range rawPairs {
		pair, ok := outboundvoice.BuildAnonymizedFewShotPair(rp.Before, rp.After)
		if !ok || kb.PrivateProfileLine(pair.Before) || kb.PrivateProfileLine(pair.After) {
			continue
		}
		incoming = append(incoming, pair)
		if i < len(sentIDs) {
			keptIDs = append(keptIDs, sentIDs[i])
		}
	}
	if len(incoming) < minEdits || len(sources) == 0 {
		return assistantwire.MemoryDreamProposalRecord{}, false
	}
	existingPairs := outboundvoice.ParseFewShotStyle(currentStyle)
	pairs, formatted := outboundvoice.MergeAndFormatFewShotPairs(existingPairs, incoming)
	cleanAfter := kb.SanitizeCommunicationStyle(formatted)
	if len(pairs) == 0 || cleanAfter == "" || cleanAfter != formatted || cleanAfter == currentStyle {
		return assistantwire.MemoryDreamProposalRecord{}, false
	}
	if allowWrite != nil && !allowWrite(cleanAfter) {
		return assistantwire.MemoryDreamProposalRecord{}, false
	}
	return assistantwire.MemoryDreamProposalRecord{
		MemoryDreamProposal: assistantwire.MemoryDreamProposal{
			ID:          assistantwire.MemoryDreamProposalID(fmt.Sprintf("%013d-%s", now.UTC().UnixMilli(), nonce)),
			Scope:       assistantwire.MemoryDreamProposalScopeEntityStyle,
			Status:      assistantwire.MemoryDreamProposalStatusPending,
			EntityKey:   entityKey,
			EntityLabel: entityLabel,
			EntityKind:  ProposalEntityKind(kind),
			Lang:        lang,
			Before:      currentStyle,
			After:       cleanAfter,
			Pairs:       pairs,
			Summary:     FormatEntityStyleSummary(entityLabel, lang, len(pairs)),
			Sources:     sources,
			SentIds:     keptIDs,
			CreatedAt:   now.UTC().Format(time.RFC3339),
		},
		SeedSource:      seedSource,
		SeedConv:        seedConv,
		SeedContact:     seedContact,
		AllowPerson:     allowPerson,
		ExtraAliases:    extraAliases,
		StyleID:         assistantwire.MemoryDreamStyleEntityID(entityID),
		StyleRevision:   revision,
		MaxRowID:        maxRowID,
		OldestScannedID: oldestScannedID,
		Cutoff:          cutoff,
	}, true
}
