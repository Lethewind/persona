package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	proposalsFileName = "proposals.json"
	tasteFileName     = "taste.json"
	auditFileName     = "audit.jsonl"

	// Keep the existing status vocabulary readable by older installations.
	// Approval is the decision. Its execution still failed without a runner.
	noExecutor  = "Choice recorded only. No executor is available."
	interrupted = "No confirmed execution result. Check the action before retrying."
)

var errExecutionSave = errors.New("could not save execution state")

type persistedProposals struct {
	// Private to the active proposal. These are never part of a public Proposal.
	Retired   map[ProposalID][]DecisionID `json:"retired_decisions,omitempty"`
	NextSeq   int                         `json:"next_seq"`
	Proposals []Proposal                  `json:"proposals"`
}

type persistedTaste struct {
	Records []TasteRecord `json:"records"`
}

// Store persists proposals, taste weights, and append-only audit logs atomically in data_dir.
type Store struct {
	mu        sync.Mutex
	dir       string
	cfg       Config
	now       func() time.Time
	nextSeq   int
	proposals []Proposal
	retired   map[ProposalID][]DecisionID
	taste     map[Category]TasteRecord
}

// Older releases formatted the tool name as a successful result without
// invoking it. Match only that exact format, preserving all other receipts.
func (p Proposal) placeholder(summary string) bool {
	legacy := "dispatched " + p.ExecSpec.Tool
	if p.ExecSpec.Target != "" {
		legacy += " on " + p.ExecSpec.Target
	}
	return summary == legacy
}

func OpenStore(dir string, cfg Config, now func() time.Time) (*Store, error) {
	if dir == "" {
		return nil, errors.New("store directory is required")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	if now == nil {
		now = time.Now
	}
	s := &Store{
		dir:     dir,
		cfg:     cfg.Normalized(),
		now:     now,
		taste:   make(map[Category]TasteRecord, len(AllCategories)),
		retired: make(map[ProposalID][]DecisionID),
	}
	for _, cat := range AllCategories {
		s.taste[cat] = TasteRecord{Category: cat, Weight: 1.0}
	}
	if err := s.load(); err != nil {
		return nil, err
	}
	// Never resume an in-flight dispatch. Retain an open undo window, but
	// never extend it. Older versions returned a tool name as a fake receipt.
	nowUTC := now().UTC()
	changed := false
	for i := range s.proposals {
		p := &s.proposals[i]
		switch p.Status {
		case StatusUndoWait:
			if p.UndoUntil != nil && nowUTC.Before(*p.UndoUntil) {
				continue
			}
			fallthrough
		case StatusQueued, StatusRunning:
			p.Status, p.ErrorMessage = StatusFailed, interrupted
		case StatusDone:
			switch {
			case p.placeholder(p.ResultSummary):
				p.Status, p.ErrorMessage = StatusFailed, noExecutor
			case strings.TrimSpace(p.ResultSummary) == "":
				p.Status, p.ErrorMessage = StatusFailed, interrupted
			default:
				continue
			}
		default:
			continue
		}
		p.UndoUntil, p.ResultSummary = nil, ""
		changed = true
	}
	if changed {
		if err := s.saveProposalsLocked(); err != nil {
			return nil, err
		}
	}
	return s, nil
}

func (s *Store) waitingApprovals() []Proposal {
	s.mu.Lock()
	defer s.mu.Unlock()
	var waiting []Proposal
	for _, p := range s.proposals {
		if p.Status == StatusUndoWait {
			waiting = append(waiting, p.Clone())
		}
	}
	return waiting
}

func (s *Store) SetConfig(cfg Config) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg = cfg.Normalized()
}

func (s *Store) Config() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

func (s *Store) load() error {
	pPath := filepath.Join(s.dir, proposalsFileName)
	if b, err := os.ReadFile(pPath); err == nil && len(b) > 0 {
		var disk persistedProposals
		if err := json.Unmarshal(b, &disk); err != nil {
			return fmt.Errorf("decode %s: %w", proposalsFileName, err)
		}
		s.nextSeq = disk.NextSeq
		s.proposals = disk.Proposals
		for _, p := range s.proposals {
			if ids := disk.Retired[p.ID]; len(ids) > 0 && p.Status != StatusDone && p.Status != StatusExpired {
				s.retired[p.ID] = ids
			}
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	tPath := filepath.Join(s.dir, tasteFileName)
	if b, err := os.ReadFile(tPath); err == nil && len(b) > 0 {
		var disk persistedTaste
		if err := json.Unmarshal(b, &disk); err != nil {
			return fmt.Errorf("decode %s: %w", tasteFileName, err)
		}
		for _, rec := range disk.Records {
			rec.RecomputeWeight()
			s.taste[rec.Category] = rec
		}
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

func (s *Store) saveProposalsLocked() error {
	payload := persistedProposals{
		NextSeq:   s.nextSeq,
		Proposals: s.proposals,
	}
	// Once a proposal is terminal it cannot accept any further decisions.
	// Drop its retired keys with the same write, never before a failed save.
	payload.Retired = make(map[ProposalID][]DecisionID)
	for _, p := range s.proposals {
		if ids := s.retired[p.ID]; len(ids) > 0 && p.Status != StatusDone && p.Status != StatusExpired {
			payload.Retired[p.ID] = ids
		}
	}
	if err := atomicWriteJSON(filepath.Join(s.dir, proposalsFileName), payload); err != nil {
		return err
	}
	s.retired = payload.Retired
	return nil
}

func (s *Store) saveTasteLocked() error {
	recs := make([]TasteRecord, 0, len(AllCategories))
	for _, cat := range AllCategories {
		rec := s.taste[cat]
		rec.Category = cat
		rec.RecomputeWeight()
		recs = append(recs, rec)
	}
	return atomicWriteJSON(filepath.Join(s.dir, tasteFileName), persistedTaste{Records: recs})
}

func (s *Store) appendAuditLocked(entry AuditEntry) error {
	b, err := json.Marshal(entry)
	if err != nil {
		return err
	}
	b = append(b, '\n')
	f, err := os.OpenFile(filepath.Join(s.dir, auditFileName), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, werr := f.Write(b)
	cerr := f.Close()
	if werr != nil {
		return werr
	}
	return cerr
}

func atomicWriteJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	tmp := fmt.Sprintf("%s.tmp.%d", path, time.Now().UnixNano())
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// expireLocked marks overdue pending/undo_wait proposals as expired.
func (s *Store) expireLocked(now time.Time) bool {
	changed := false
	for i := range s.proposals {
		p := &s.proposals[i]
		if (p.Status == StatusPending || p.Status == StatusUndoWait) && p.ExpiresAt != nil && !p.ExpiresAt.After(now) {
			p.Status = StatusExpired
			p.UndoUntil = nil
			p.UpdatedAt = now
			changed = true
		}
	}
	return changed
}

// AddProposal validates and inserts a new proposal respecting cooldown, dedupe, and deck cap.
func (s *Store) AddProposal(in ProposeInput) (Proposal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now().UTC()
	if err := in.Validate(now); err != nil {
		return Proposal{}, err
	}
	s.expireLocked(now)

	rec := s.taste[in.Category]
	if !in.Force && rec.InCooldown(now) {
		return Proposal{}, ErrCategoryCooldown
	}

	if in.DedupeKey != "" {
		for _, p := range s.proposals {
			if p.DedupeKey == in.DedupeKey && (p.Status == StatusPending || p.Status == StatusUndoWait || p.Status == StatusQueued || p.Status == StatusRunning) {
				return Proposal{}, ErrDuplicateProposal
			}
		}
	}

	s.nextSeq++
	id := ProposalID(fmt.Sprintf("qp_%06d", s.nextSeq))
	p := Proposal{
		ID:            id,
		DedupeKey:     in.DedupeKey,
		Category:      in.Category,
		TriggerReason: in.TriggerReason,
		Title:         in.Title,
		Subtitle:      in.Subtitle,
		Actions:       append([]string(nil), in.Actions...),
		Evidence:      in.Evidence,
		RiskLevel:     in.RiskLevel,
		Confidence:    in.Confidence,
		SavedMins:     in.SavedMins,
		ExecSpec:      in.ExecSpec,
		Status:        StatusPending,
		CreatedAt:     now,
		UpdatedAt:     now,
		ExpiresAt:     in.ExpiresAt,
	}
	if p.ExecSpec.Params != nil {
		p.ExecSpec.Params = append([]ExecParam(nil), p.ExecSpec.Params...)
	}

	// Prepend so newly arrived high-priority cards surface at the top.
	s.proposals = append([]Proposal{p}, s.proposals...)
	s.evictExcessPendingLocked(now)

	// Read back the real stored entry after eviction: if the deck was already full
	// with higher-priority proposals, s.proposals[0] is now marked expired.
	stored := s.proposals[0]
	evicted := stored.Status != StatusPending

	if err := s.saveProposalsLocked(); err != nil {
		return Proposal{}, err
	}
	auditEvent := "proposed"
	if evicted {
		auditEvent = "evicted"
	}
	_ = s.appendAuditLocked(AuditEntry{
		Timestamp:  now,
		Event:      auditEvent,
		ProposalID: stored.ID,
		Status:     stored.Status,
		Tool:       stored.ExecSpec.Tool,
		Detail:     stored.Title,
	})
	if evicted {
		return stored.Clone(), ErrDeckFull
	}
	return stored.Clone(), nil
}

// evictExcessPendingLocked enforces cfg.MaxPending by expiring the lowest-priority pending items.
func (s *Store) evictExcessPendingLocked(now time.Time) {
	var pendingIdx []int
	for i := range s.proposals {
		if s.proposals[i].Status == StatusPending {
			pendingIdx = append(pendingIdx, i)
		}
	}
	if len(pendingIdx) <= s.cfg.MaxPending {
		return
	}
	// Sort descending by effective priority (confidence * taste weight, then newest).
	sort.SliceStable(pendingIdx, func(a, b int) bool {
		pa := s.proposals[pendingIdx[a]]
		pb := s.proposals[pendingIdx[b]]
		sa := float64(pa.Confidence) * s.taste[pa.Category].Weight
		sb := float64(pb.Confidence) * s.taste[pb.Category].Weight
		if sa != sb {
			return sa > sb
		}
		return pa.CreatedAt.After(pb.CreatedAt)
	})
	for _, idx := range pendingIdx[s.cfg.MaxPending:] {
		s.proposals[idx].Status = StatusExpired
		s.proposals[idx].UpdatedAt = now
	}
}

// Deck returns pending proposals ordered by priority, plus stats and taste records.
func (s *Store) Deck() ([]Proposal, DeckStats, []TasteRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now().UTC()
	if s.expireLocked(now) {
		if err := s.saveProposalsLocked(); err != nil {
			return nil, DeckStats{}, nil, err
		}
	}

	var pending []Proposal
	var stats DeckStats
	for _, p := range s.proposals {
		switch p.Status {
		case StatusPending:
			pending = append(pending, p.Clone())
			stats.PendingCount++
		case StatusUndoWait, StatusQueued, StatusRunning, StatusFailed:
			if p.Decision == DecisionApprove {
				stats.ApprovedCount++
			}
		case StatusDone:
			stats.ApprovedCount++
			stats.SavedMins += p.SavedMins
		case StatusDeferred:
			stats.DeferredCount++
		case StatusRejected:
			stats.RejectedCount++
		}
	}

	sort.SliceStable(pending, func(i, j int) bool {
		si := float64(pending[i].Confidence) * s.taste[pending[i].Category].Weight
		sj := float64(pending[j].Confidence) * s.taste[pending[j].Category].Weight
		if si != sj {
			return si > sj
		}
		return pending[i].CreatedAt.After(pending[j].CreatedAt)
	})

	taste := s.tasteSnapshotLocked()
	return pending, stats, taste, nil
}

func (s *Store) tasteSnapshotLocked() []TasteRecord {
	out := make([]TasteRecord, 0, len(AllCategories))
	for _, cat := range AllCategories {
		rec := s.taste[cat]
		rec.Category = cat
		rec.RecomputeWeight()
		if rec.CooldownUntil != nil {
			t := *rec.CooldownUntil
			rec.CooldownUntil = &t
		}
		out = append(out, rec)
	}
	return out
}

// Taste returns current per-category preference weights and cooldown status.
func (s *Store) Taste() []TasteRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tasteSnapshotLocked()
}

// History returns non-pending proposals filtered by optional decision.
func (s *Store) History(filter Decision, limit int) []Proposal {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now().UTC()
	if s.expireLocked(now) {
		_ = s.saveProposalsLocked()
	}

	if limit <= 0 || limit > 200 {
		limit = 50
	}
	var out []Proposal
	for _, p := range s.proposals {
		if p.Status == StatusPending {
			continue
		}
		if filter != "" && p.Decision != filter {
			continue
		}
		out = append(out, p.Clone())
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].UpdatedAt.After(out[j].UpdatedAt)
	})
	if len(out) > limit {
		out = out[:limit]
	}
	return out
}

// Get returns a single proposal by ID.
func (s *Store) Get(id ProposalID) (Proposal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, p := range s.proposals {
		if p.ID == id {
			return p.Clone(), nil
		}
	}
	return Proposal{}, ErrNotFound
}

// LatestUndoable returns the most recently updated proposal that can still be undone.
func (s *Store) LatestUndoable() (Proposal, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now().UTC()
	var best *Proposal
	for i := range s.proposals {
		p := &s.proposals[i]
		if (p.Status == StatusUndoWait && p.UndoUntil != nil && now.Before(*p.UndoUntil)) || p.Status == StatusRejected || p.Status == StatusDeferred {
			if best == nil || p.UpdatedAt.After(best.UpdatedAt) {
				best = p
			}
		}
	}
	if best == nil {
		return Proposal{}, false
	}
	return best.Clone(), true
}

// DecideResult reports the outcome of applying a decision.
type DecideResult struct {
	Proposal   Proposal `json:"proposal"`
	Idempotent bool     `json:"idempotent"`
}

// saveDecisionLocked keeps a failed decision or undo out of the in-memory
// deck too. Restore the proposal if saving the taste update failed.
func (s *Store) saveDecisionLocked(p *Proposal, before Proposal, taste TasteRecord) error {
	prior := s.retired[p.ID]
	if before.DecisionID != "" && before.DecisionID != p.DecisionID {
		s.retired[p.ID] = append(prior, before.DecisionID)
	}
	rollback := func() {
		*p, s.taste[before.Category] = before, taste
		s.retired[p.ID] = prior
	}
	if err := s.saveProposalsLocked(); err != nil {
		rollback()
		return err
	}
	if err := s.saveTasteLocked(); err != nil {
		rollback()
		return errors.Join(err, s.saveProposalsLocked())
	}
	return nil
}

// ApplyDecision records approve/reject/defer atomically and updates taste weights.
func (s *Store) ApplyDecision(id ProposalID, decision Decision, decisionID DecisionID, note string) (DecideResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now().UTC()
	s.expireLocked(now)

	idx := s.findIndexLocked(id)
	if idx < 0 {
		return DecideResult{}, ErrNotFound
	}
	p := &s.proposals[idx]

	// Idempotent replay check.
	decisionID, err := ParseDecisionID(string(decisionID))
	if err != nil {
		return DecideResult{}, err
	}
	if slices.Contains(s.retired[id], decisionID) {
		return DecideResult{}, ErrInvalidTransition
	}
	if _, err := ParseDecision(string(decision)); err != nil {
		return DecideResult{}, err
	}
	if p.DecisionID == decisionID {
		if decision != p.Decision || strings.TrimSpace(note) != p.Note {
			return DecideResult{}, ErrInvalidTransition
		}
		return DecideResult{Proposal: p.Clone(), Idempotent: true}, nil
	}
	if p.Status == StatusExpired {
		return DecideResult{}, ErrExpired
	}
	// Allow approving a previously deferred card (after follow-up note), or deciding a pending card.
	if p.Status != StatusPending && !(p.Status == StatusDeferred && decision == DecisionApprove) {
		return DecideResult{}, fmt.Errorf("%w: cannot apply %s from %s", ErrInvalidTransition, decision, p.Status)
	}

	before, rec := *p, s.taste[p.Category]
	prior := &TasteSnapshot{ConsecutiveSkips: rec.ConsecutiveSkips}
	if rec.CooldownUntil != nil {
		t := *rec.CooldownUntil
		prior.CooldownUntil = &t
	}
	p.PriorTaste = prior

	// If transitioning from deferred -> approve, decrement deferred count first.
	if p.Status == StatusDeferred && rec.Deferred > 0 {
		rec.Deferred--
	}

	p.Decision = decision
	p.DecisionID = decisionID
	p.Note = strings.TrimSpace(note)
	p.UpdatedAt = now
	p.UndoUntil = nil

	switch decision {
	case DecisionApprove:
		rec.Approved++
		rec.ConsecutiveSkips = 0
		rec.CooldownUntil = nil
		if s.cfg.UndoWindowSeconds > 0 {
			p.Status = StatusUndoWait
			u := now.Add(time.Duration(s.cfg.UndoWindowSeconds) * time.Second)
			p.UndoUntil = &u
		} else {
			p.Status = StatusQueued
		}
	case DecisionReject:
		rec.Rejected++
		rec.ConsecutiveSkips++
		if rec.ConsecutiveSkips >= s.cfg.CooldownSkipThreshold {
			cd := now.Add(time.Duration(s.cfg.CooldownDays) * 24 * time.Hour)
			rec.CooldownUntil = &cd
		}
		p.Status = StatusRejected
	case DecisionDefer:
		rec.Deferred++
		p.Status = StatusDeferred
	}

	rec.RecomputeWeight()
	oldTaste := s.taste[p.Category]
	s.taste[p.Category] = rec
	if err := s.saveDecisionLocked(p, before, oldTaste); err != nil {
		return DecideResult{}, err
	}
	_ = s.appendAuditLocked(AuditEntry{
		Timestamp:  now,
		Event:      "decided",
		ProposalID: p.ID,
		DecisionID: decisionID,
		Decision:   decision,
		Status:     p.Status,
		Tool:       p.ExecSpec.Tool,
		SendID:     p.ExecSpec.SendID,
		Detail:     p.Note,
	})
	return DecideResult{Proposal: p.Clone(), Idempotent: false}, nil
}

// Undo restores a proposal from undo_wait, rejected, or deferred back to pending and rolls back taste.
func (s *Store) Undo(id ProposalID) (Proposal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now().UTC()
	idx := s.findIndexLocked(id)
	if idx < 0 {
		return Proposal{}, ErrNotFound
	}
	p := &s.proposals[idx]
	switch p.Status {
	case StatusQueued, StatusRunning, StatusDone, StatusFailed:
		return Proposal{}, ErrAlreadyExecuting
	case StatusUndoWait:
		if p.UndoUntil == nil || !now.Before(*p.UndoUntil) {
			return Proposal{}, ErrAlreadyExecuting
		}
	case StatusRejected, StatusDeferred:
		// Allowed.
	default:
		return Proposal{}, fmt.Errorf("%w: cannot undo from %s", ErrInvalidTransition, p.Status)
	}

	before, rec := *p, s.taste[p.Category]
	switch p.Decision {
	case DecisionApprove:
		if rec.Approved > 0 {
			rec.Approved--
		}
	case DecisionReject:
		if rec.Rejected > 0 {
			rec.Rejected--
		}
	case DecisionDefer:
		if rec.Deferred > 0 {
			rec.Deferred--
		}
	}
	if p.PriorTaste != nil {
		rec.ConsecutiveSkips = p.PriorTaste.ConsecutiveSkips
		rec.CooldownUntil = p.PriorTaste.CooldownUntil
	}
	rec.RecomputeWeight()
	p.Status = StatusPending
	p.Decision = ""
	// Retain the last key privately to refuse a delayed retry after cancellation.
	p.UndoUntil = nil
	p.PriorTaste = nil
	p.UpdatedAt = now

	oldTaste := s.taste[p.Category]
	s.taste[p.Category] = rec
	if err := s.saveDecisionLocked(p, before, oldTaste); err != nil {
		return Proposal{}, err
	}
	_ = s.appendAuditLocked(AuditEntry{
		Timestamp:  now,
		Event:      "undone",
		ProposalID: p.ID,
		DecisionID: before.DecisionID,
		Decision:   before.Decision,
		Status:     p.Status,
	})
	return p.Clone(), nil
}

// Requeue puts a rejected, deferred, or failed proposal back to pending without altering taste history.
func (s *Store) Requeue(id ProposalID) (Proposal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now().UTC()
	idx := s.findIndexLocked(id)
	if idx < 0 {
		return Proposal{}, ErrNotFound
	}
	p := &s.proposals[idx]
	if p.Status != StatusDeferred && p.Status != StatusRejected && p.Status != StatusFailed {
		return Proposal{}, fmt.Errorf("%w: cannot requeue from %s", ErrInvalidTransition, p.Status)
	}
	if p.ExpiresAt != nil && !p.ExpiresAt.After(now) {
		return Proposal{}, ErrExpired
	}
	before := *p
	p.Status = StatusPending
	p.Decision = ""
	// Retain the last key privately to refuse a delayed retry after cancellation.
	p.UndoUntil = nil
	p.ErrorMessage, p.ResultSummary = "", ""
	p.UpdatedAt = now

	if err := s.saveProposalsLocked(); err != nil {
		*p = before
		return Proposal{}, err
	}
	_ = s.appendAuditLocked(AuditEntry{
		Timestamp:  now,
		Event:      "requeued",
		ProposalID: p.ID,
		Status:     p.Status,
	})
	return p.Clone(), nil
}

// Advance only the decision claimed by this timer or runner.
func (s *Store) transitionExecution(expected Proposal, to ProposalStatus, summary, errMsg string) (Proposal, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := s.now().UTC()
	idx := s.findIndexLocked(expected.ID)
	if idx < 0 {
		return Proposal{}, ErrNotFound
	}
	p := &s.proposals[idx]
	if p.Status != expected.Status || p.Decision != DecisionApprove || p.DecisionID != expected.DecisionID {
		return Proposal{}, ErrInvalidTransition
	}
	switch p.Status {
	case StatusRunning:
		if to != StatusFailed && to != StatusDone {
			return Proposal{}, ErrInvalidTransition
		}
		if to == StatusDone && (errMsg != "" || strings.TrimSpace(summary) == "" || p.placeholder(summary)) {
			to, summary, errMsg = StatusFailed, "", interrupted
		}
	case StatusUndoWait, StatusQueued:
		if to != StatusFailed && to != StatusRunning || p.UndoUntil != nil && now.Before(*p.UndoUntil) {
			return Proposal{}, ErrInvalidTransition
		}
	default:
		return Proposal{}, ErrInvalidTransition
	}
	if p.Status != StatusRunning && p.ExpiresAt != nil && !p.ExpiresAt.After(now) {
		to, summary, errMsg = StatusExpired, "", ""
	}

	before := *p
	p.Status, p.UpdatedAt, p.UndoUntil = to, now, nil
	p.ResultSummary, p.ErrorMessage = summary, errMsg
	if err := s.saveProposalsLocked(); err != nil {
		*p = before
		return Proposal{}, fmt.Errorf("%w: %w", errExecutionSave, err)
	}
	_ = s.appendAuditLocked(AuditEntry{
		Timestamp:  now,
		Event:      "execution_" + string(to),
		ProposalID: p.ID,
		DecisionID: p.DecisionID,
		Decision:   p.Decision,
		Status:     p.Status,
		Tool:       p.ExecSpec.Tool,
		SendID:     p.ExecSpec.SendID,
		Detail:     summary + errMsg,
	})
	return p.Clone(), nil
}

func (s *Store) findIndexLocked(id ProposalID) int {
	for i := range s.proposals {
		if s.proposals[i].ID == id {
			return i
		}
	}
	return -1
}
