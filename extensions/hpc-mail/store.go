package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Retention limits bound persisted queues (maxPendingDeliveryKeep=2000 active pending, maxInboxItemsKeep=4000
// delivered history up to maxInboxAge=8d); inbox.go emits up to 4000 items per frame within the 16 MiB RPC budget.
const (
	stateSchemaVersion     = 1
	maxProcessedIDsKeep    = 2000
	maxPendingDeliveryKeep = 2000
	maxInboxItemsKeep      = 4000
	maxInboxAge            = 8 * 24 * time.Hour
)

var errPendingQueueFull = errors.New("pending delivery queue is at bounded capacity")

type persistedState struct {
	Version int                    `json:"version"`
	Scopes  map[string]*scopeState `json:"scopes"`
}

type catchupState struct {
	Active      bool   `json:"active"`
	BaseAfterID int64  `json:"base_after_id"`
	NextCursor  string `json:"next_cursor,omitempty"`
	HighWaterID int64  `json:"high_water_id"`
	OriginSince string `json:"origin_since,omitempty"`
}

type idRange struct {
	Start int64 `json:"start"`
	End   int64 `json:"end"`
}

type addrRecoveryState struct {
	Active        bool      `json:"active"`
	BaseAfterID   int64     `json:"base_after_id"`
	NextCursor    string    `json:"next_cursor,omitempty"`
	OriginSince   string    `json:"origin_since,omitempty"`
	SweepPending  bool      `json:"sweep_pending,omitempty"`
	FullBackfill  bool      `json:"full_backfill,omitempty"`
	PendingRanges []idRange `json:"pending_ranges,omitempty"`
	RetryCount    int       `json:"retry_count,omitempty"`
	NextRetryAt   time.Time `json:"next_retry_at,omitzero"`
}

type scopeState struct {
	Initialized          bool                          `json:"initialized"`
	AfterID              int64                         `json:"after_id"`
	Catchup              *catchupState                 `json:"catchup,omitempty"`
	AddrCatchup          map[string]*catchupState      `json:"addr_catchup,omitempty"`
	AddrRecovery         map[string]*addrRecoveryState `json:"addr_recovery,omitempty"`
	KnownAddresses       []string                      `json:"known_addresses,omitempty"`
	ProcessedIDs         []int64                       `json:"processed_ids,omitempty"`
	ScannedIDs           []int64                       `json:"scanned_ids,omitempty"`
	PendingDelivery      []storedInboxEntry            `json:"pending_delivery,omitempty"`
	ParkedPending        []storedInboxEntry            `json:"parked_pending,omitempty"`
	ParkedOverflowCount  int                           `json:"parked_overflow_count,omitempty"`
	ParkedBlockedAddrs   []string                      `json:"parked_blocked_addrs,omitempty"`
	InboxItems           []storedInboxEntry            `json:"inbox_items,omitempty"`
	OverflowDroppedCount int                           `json:"overflow_dropped_count,omitempty"`
	UpdatedAt            time.Time                     `json:"updated_at"`
}

type storedInboxEntry struct {
	MessageID       int64     `json:"message_id"`
	Address         string    `json:"address"`
	Domain          string    `json:"domain"`
	FromAddress     string    `json:"from_address"`
	FromName        string    `json:"from_name"`
	Subject         string    `json:"subject"`
	Kind            string    `json:"kind"`
	Preview         string    `json:"preview"`
	Context         string    `json:"context"`
	At              time.Time `json:"at"`
	RetainedAt      time.Time `json:"retained_at,omitempty"`
	Tier            string    `json:"tier,omitempty"`
	RuleTier        string    `json:"rule_tier,omitempty"`
	Why             string    `json:"why,omitempty"`
	HasVerification bool      `json:"has_verification"`
	AuthFailed      bool      `json:"auth_failed"`
	AuthUnknown     bool      `json:"auth_unknown,omitempty"`
	PromptInjection bool      `json:"prompt_injection"`
	RiskUnknown     bool      `json:"risk_unknown,omitempty"`
}

type stateStore struct {
	mu              sync.Mutex
	path            string
	data            persistedState
	writeHook       func(encoded []byte) error
	preFinalizeHook func() error
	renameHook      func(oldpath, newpath string) error
}

func openStateStore(dataDir string) (*stateStore, error) {
	s := &stateStore{
		data: persistedState{
			Version: stateSchemaVersion,
			Scopes:  make(map[string]*scopeState),
		},
	}
	if dataDir == "" {
		return s, nil
	}
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return nil, err
	}
	s.path = filepath.Join(dataDir, "state.json")
	raw, err := os.ReadFile(s.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return s, nil
		}
		return nil, err
	}
	if len(raw) == 0 {
		return s, nil
	}
	var loaded persistedState
	if err := json.Unmarshal(raw, &loaded); err != nil {
		return nil, err
	}
	if loaded.Version != 0 && loaded.Version != stateSchemaVersion {
		return nil, errors.New("unsupported state schema version")
	}
	if loaded.Scopes == nil {
		loaded.Scopes = make(map[string]*scopeState)
	}
	loaded.Version = stateSchemaVersion
	s.data = loaded
	return s, nil
}

func cloneCatchup(c *catchupState) *catchupState {
	if c == nil {
		return nil
	}
	cp := *c
	return &cp
}

func cloneAddrCatchup(m map[string]*catchupState) map[string]*catchupState {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]*catchupState, len(m))
	for k, v := range m {
		if v != nil {
			out[k] = cloneCatchup(v)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func cloneAddrRecovery(m map[string]*addrRecoveryState) map[string]*addrRecoveryState {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]*addrRecoveryState, len(m))
	for k, v := range m {
		if v != nil {
			cp := *v
			cp.PendingRanges = slices.Clone(v.PendingRanges)
			out[k] = &cp
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func cloneScopeState(sc *scopeState) scopeState {
	if sc == nil {
		return scopeState{}
	}
	cp := *sc
	cp.Catchup = cloneCatchup(sc.Catchup)
	cp.AddrCatchup = cloneAddrCatchup(sc.AddrCatchup)
	cp.AddrRecovery = cloneAddrRecovery(sc.AddrRecovery)
	cp.KnownAddresses = slices.Clone(sc.KnownAddresses)
	cp.ProcessedIDs = slices.Clone(sc.ProcessedIDs)
	cp.ScannedIDs = slices.Clone(sc.ScannedIDs)
	cp.PendingDelivery = slices.Clone(sc.PendingDelivery)
	cp.ParkedPending = slices.Clone(sc.ParkedPending)
	cp.ParkedBlockedAddrs = slices.Clone(sc.ParkedBlockedAddrs)
	cp.InboxItems = slices.Clone(sc.InboxItems)
	return cp
}

func catchupEqual(a, b *catchupState) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

func addrCatchupEqual(a, b map[string]*catchupState) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok || !catchupEqual(va, vb) {
			return false
		}
	}
	return true
}

func addrRecoveryStateEqual(a, b *addrRecoveryState) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Active == b.Active &&
		a.BaseAfterID == b.BaseAfterID &&
		a.NextCursor == b.NextCursor &&
		a.OriginSince == b.OriginSince &&
		a.SweepPending == b.SweepPending &&
		a.FullBackfill == b.FullBackfill &&
		a.RetryCount == b.RetryCount &&
		a.NextRetryAt.Equal(b.NextRetryAt) &&
		slices.Equal(a.PendingRanges, b.PendingRanges)
}

func addrRecoveryMapEqual(a, b map[string]*addrRecoveryState) bool {
	if len(a) != len(b) {
		return false
	}
	for k, va := range a {
		vb, ok := b[k]
		if !ok || !addrRecoveryStateEqual(va, vb) {
			return false
		}
	}
	return true
}

func scopeSemanticallyEqual(a, b *scopeState) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Initialized == b.Initialized &&
		a.AfterID == b.AfterID &&
		a.OverflowDroppedCount == b.OverflowDroppedCount &&
		a.ParkedOverflowCount == b.ParkedOverflowCount &&
		catchupEqual(a.Catchup, b.Catchup) &&
		addrCatchupEqual(a.AddrCatchup, b.AddrCatchup) &&
		addrRecoveryMapEqual(a.AddrRecovery, b.AddrRecovery) &&
		slices.Equal(a.KnownAddresses, b.KnownAddresses) &&
		slices.Equal(a.ProcessedIDs, b.ProcessedIDs) &&
		slices.Equal(a.ScannedIDs, b.ScannedIDs) &&
		slices.Equal(a.PendingDelivery, b.PendingDelivery) &&
		slices.Equal(a.ParkedPending, b.ParkedPending) &&
		slices.Equal(a.ParkedBlockedAddrs, b.ParkedBlockedAddrs) &&
		slices.Equal(a.InboxItems, b.InboxItems)
}

func (s *stateStore) snapshot(scopeFP string) scopeState {
	s.mu.Lock()
	defer s.mu.Unlock()
	sc := s.data.Scopes[scopeFP]
	return cloneScopeState(sc)
}

func (s *stateStore) otherScopeCount(scopeFP string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for k := range s.data.Scopes {
		if k != scopeFP {
			n++
		}
	}
	return n
}

func (s *stateStore) pendingCapacityRemaining(scopeFP string) int {
	freeSlots, _, _ := s.pendingUsageForPolicy(scopeFP, nil, 0, "")
	return freeSlots
}

func (s *stateStore) pendingUsageForPolicy(scopeFP string, allows func(string) bool, byteBudget int, rules string) (freeSlots int, freeBytes int, activeAllowedCount int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	sc := s.data.Scopes[scopeFP]
	if sc == nil {
		if byteBudget <= 0 {
			byteBudget = 0
		}
		return maxPendingDeliveryKeep, byteBudget, 0
	}
	return computePendingUsage(sc.PendingDelivery, allows, byteBudget, rules)
}

func computePendingUsage(pending []storedInboxEntry, allows func(string) bool, byteBudget int, rules string) (freeSlots int, freeBytes int, activeAllowedCount int) {
	rulesCost := encodedRulesCost(rules)
	usedBytes := 256
	for _, entry := range pending {
		if allows == nil || allows(entry.Address) {
			activeAllowedCount++
			usedBytes += estimateEntryRPCBytes(entry, rulesCost)
		}
	}
	// Unified slot calculation counts permitted active entries (total PendingDelivery stays bounded <= maxPendingDeliveryKeep).
	usedSlots := activeAllowedCount
	if allows == nil {
		usedSlots = len(pending)
	}
	freeSlots = maxPendingDeliveryKeep - usedSlots
	if freeSlots < 0 {
		freeSlots = 0
	}
	if byteBudget > 0 {
		freeBytes = byteBudget - usedBytes
		if freeBytes < 0 {
			freeBytes = 0
		}
	}
	return freeSlots, freeBytes, activeAllowedCount
}

func (s *stateStore) markInitialized(scopeFP string, afterID int64, knownAddrs []string) error {
	return s.markInitializedWithGuard(scopeFP, afterID, knownAddrs, nil)
}

func (s *stateStore) markInitializedWithGuard(scopeFP string, afterID int64, knownAddrs []string, finalize func(func() error) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if finalize != nil {
		if err := finalize(nil); err != nil {
			return err
		}
	}
	cur := s.data.Scopes[scopeFP]
	next := cloneScopeState(cur)
	next.Initialized = true
	if afterID > next.AfterID {
		next.AfterID = afterID
	}
	if knownAddrs != nil {
		addrs := slices.Clone(knownAddrs)
		slices.Sort(addrs)
		next.KnownAddresses = addrs
	}
	if cur != nil && scopeSemanticallyEqual(cur, &next) {
		return nil
	}
	next.UpdatedAt = time.Now().UTC()
	return s.commitScopeLocked(scopeFP, &next, finalize)
}

func (s *stateStore) isProcessed(scopeFP string, id int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	sc := s.data.Scopes[scopeFP]
	if sc == nil {
		return false
	}
	if id <= sc.AfterID {
		return true
	}
	return scopeHasExactID(sc, id) || slices.Contains(sc.ScannedIDs, id)
}

// hasExactID checks explicit processed/pending/history records without the global AfterID watermark
// so dynamic newly added mailboxes can still deliver older IDs <= AfterID once.
func (s *stateStore) hasExactID(scopeFP string, id int64) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	sc := s.data.Scopes[scopeFP]
	if sc == nil {
		return false
	}
	return scopeHasExactID(sc, id)
}

func scopeHasExactID(sc *scopeState, id int64) bool {
	if slices.Contains(sc.ProcessedIDs, id) {
		return true
	}
	for _, it := range sc.PendingDelivery {
		if it.MessageID == id {
			return true
		}
	}
	for _, it := range sc.ParkedPending {
		if it.MessageID == id {
			return true
		}
	}
	for _, it := range sc.InboxItems {
		if it.MessageID == id {
			return true
		}
	}
	return false
}

type syncCommit struct {
	MarkInitialized    bool
	Entries            []storedInboxEntry
	ExtraSeenIDs       []int64
	ExtraScannedIDs    []int64
	NewAfterID         int64
	UpdateCatchup      bool
	NextCatchup        *catchupState
	UpdateAddrCursor   string
	NextAddrCatchup    *catchupState
	UpdateAddrRecovery string
	NextAddrRecovery   *addrRecoveryState
	CompleteAddress    string
	KnownAddresses     []string
	EnforceQueueBound  bool
	ActiveAllows       func(string) bool
	Now                time.Time
	Finalize           func(func() error) error
}

// commitSyncProgress builds the next state in an isolated copy and atomically replaces state.json before publishing in memory.
func (s *stateStore) commitSyncProgress(scopeFP string, c syncCommit) (added int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.Finalize != nil {
		if err := c.Finalize(nil); err != nil {
			return 0, err
		}
	}

	cur := s.data.Scopes[scopeFP]
	next := cloneScopeState(cur)
	if c.MarkInitialized {
		next.Initialized = true
	}

	seen := make(map[int64]struct{}, len(next.ProcessedIDs)+len(next.PendingDelivery)+len(next.ParkedPending)+len(next.InboxItems))
	for _, id := range next.ProcessedIDs {
		seen[id] = struct{}{}
	}
	for _, item := range next.PendingDelivery {
		seen[item.MessageID] = struct{}{}
	}
	for _, item := range next.ParkedPending {
		seen[item.MessageID] = struct{}{}
	}
	for _, item := range next.InboxItems {
		seen[item.MessageID] = struct{}{}
	}

	var toAppend []storedInboxEntry
	for _, entry := range c.Entries {
		if entry.MessageID <= 0 {
			continue
		}
		if _, dup := seen[entry.MessageID]; dup {
			continue
		}
		seen[entry.MessageID] = struct{}{}
		toAppend = append(toAppend, entry)
	}

	if c.EnforceQueueBound {
		freeSlots, _, _ := computePendingUsage(next.PendingDelivery, c.ActiveAllows, 0, "")
		if len(toAppend) > freeSlots {
			return 0, errPendingQueueFull
		}
	}

	for _, entry := range toAppend {
		next.ProcessedIDs = append(next.ProcessedIDs, entry.MessageID)
		next.PendingDelivery = append(next.PendingDelivery, entry)
		added++
	}
	for _, id := range c.ExtraSeenIDs {
		if id <= 0 {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		next.ProcessedIDs = append(next.ProcessedIDs, id)
	}
	scannedSet := make(map[int64]struct{}, len(next.ScannedIDs)+len(c.ExtraScannedIDs))
	for _, id := range next.ScannedIDs {
		scannedSet[id] = struct{}{}
	}
	for _, id := range c.ExtraScannedIDs {
		if id <= 0 {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		if _, dup := scannedSet[id]; dup {
			continue
		}
		scannedSet[id] = struct{}{}
		next.ScannedIDs = append(next.ScannedIDs, id)
	}

	if c.UpdateCatchup {
		next.Catchup = cloneCatchup(c.NextCatchup)
	}
	if c.UpdateAddrCursor != "" {
		if c.NextAddrCatchup == nil {
			if next.AddrCatchup != nil {
				delete(next.AddrCatchup, c.UpdateAddrCursor)
				if len(next.AddrCatchup) == 0 {
					next.AddrCatchup = nil
				}
			}
		} else {
			if next.AddrCatchup == nil {
				next.AddrCatchup = make(map[string]*catchupState)
			}
			next.AddrCatchup[c.UpdateAddrCursor] = cloneCatchup(c.NextAddrCatchup)
		}
	}
	if c.UpdateAddrRecovery != "" {
		normRecKey := strings.ToLower(strings.TrimSpace(c.UpdateAddrRecovery))
		if c.NextAddrRecovery == nil {
			if next.AddrRecovery != nil {
				delete(next.AddrRecovery, normRecKey)
				if len(next.AddrRecovery) == 0 {
					next.AddrRecovery = nil
				}
			}
		} else {
			if next.AddrRecovery == nil {
				next.AddrRecovery = make(map[string]*addrRecoveryState)
			}
			cp := *c.NextAddrRecovery
			cp.PendingRanges = slices.Clone(c.NextAddrRecovery.PendingRanges)
			next.AddrRecovery[normRecKey] = &cp
		}
	}

	// Atomically retire only (address, messageID) entries belonging to currently permitted addresses.
	if len(next.AddrRecovery) > 0 {
		type addrMsgKey struct {
			addr string
			id   int64
		}
		presentByAddr := make(map[addrMsgKey]struct{}, len(next.PendingDelivery)+len(next.ParkedPending)+len(next.InboxItems))
		addPresent := func(list []storedInboxEntry) {
			for _, item := range list {
				if item.MessageID <= 0 {
					continue
				}
				normAddr := strings.ToLower(strings.TrimSpace(item.Address))
				if normAddr == "" {
					continue
				}
				if c.ActiveAllows != nil && !c.ActiveAllows(normAddr) {
					continue
				}
				presentByAddr[addrMsgKey{addr: normAddr, id: item.MessageID}] = struct{}{}
			}
		}
		addPresent(next.PendingDelivery)
		addPresent(next.ParkedPending)
		addPresent(next.InboxItems)

		for k, rec := range next.AddrRecovery {
			if rec == nil {
				delete(next.AddrRecovery, k)
				continue
			}
			normK := strings.ToLower(strings.TrimSpace(k))
			if c.ActiveAllows != nil && !c.ActiveAllows(normK) {
				continue
			}
			rec.PendingRanges = removeIDsWithLookup(rec.PendingRanges, func(id int64) bool {
				_, ok := presentByAddr[addrMsgKey{addr: normK, id: id}]
				return ok
			})
			if rec.Active && !rec.SweepPending && len(rec.PendingRanges) == 0 {
				delete(next.AddrRecovery, k)
			}
		}
		if len(next.AddrRecovery) == 0 {
			next.AddrRecovery = nil
		}
	}

	if c.CompleteAddress != "" {
		normComplete := strings.ToLower(strings.TrimSpace(c.CompleteAddress))
		if normComplete == "" {
			normComplete = c.CompleteAddress
		}
		// Never mark an address complete if unverified overflow IDs or sweep remain pending.
		if rec := next.AddrRecovery[normComplete]; rec == nil || !rec.Active {
			if !containsStringFold(next.KnownAddresses, c.CompleteAddress) {
				next.KnownAddresses = append(next.KnownAddresses, c.CompleteAddress)
				slices.Sort(next.KnownAddresses)
			}
		}
	}
	recomputeParkedOverflowSummary(&next)
	if c.KnownAddresses != nil {
		addrs := slices.Clone(c.KnownAddresses)
		slices.Sort(addrs)
		next.KnownAddresses = addrs
	}
	if c.NewAfterID > next.AfterID {
		next.AfterID = c.NewAfterID
	}

	next.ProcessedIDs = trimIDsBelowWatermark(next.ProcessedIDs, next.AfterID, maxProcessedIDsKeep)
	next.ScannedIDs = trimIDsBelowWatermark(next.ScannedIDs, next.AfterID, maxProcessedIDsKeep)

	cutoff := c.Now.Add(-maxInboxAge)
	kept := make([]storedInboxEntry, 0, len(next.InboxItems))
	for _, item := range next.InboxItems {
		retAt := historyRetentionTime(item)
		if !retAt.IsZero() && retAt.Before(cutoff) {
			continue
		}
		kept = append(kept, item)
	}
	if len(kept) > maxInboxItemsKeep {
		kept = slices.Clone(kept[:maxInboxItemsKeep])
	}
	next.InboxItems = kept

	if cur != nil && scopeSemanticallyEqual(cur, &next) {
		return 0, nil
	}
	next.UpdatedAt = c.Now.UTC()
	if err := s.commitScopeLocked(scopeFP, &next, c.Finalize); err != nil {
		return 0, err
	}
	return added, nil
}

func (s *stateStore) recordBatch(scopeFP string, entries []storedInboxEntry, newAfterID int64, now time.Time) (added int, err error) {
	return s.commitSyncProgress(scopeFP, syncCommit{
		MarkInitialized:   true,
		Entries:           entries,
		NewAfterID:        newAfterID,
		EnforceQueueBound: true,
		Now:               now,
	})
}

// promoteCollectedPending moves items already returned by in-memory inbox.collect from PendingDelivery into the
// sliding replayable InboxItems window during background sync so inbox.collect never writes disk.
const maxParkedPendingKeep = maxInboxItemsKeep

// reconcilePendingOwnership non-destructively parks uncollected PendingDelivery entries whose mailbox lost
// ownership without applying InboxItems' 8-day history retention expiry, keeps ParkedPending strictly bounded
// at maxParkedPendingKeep, rolls any >4,000 overflow back to per-address upstream recovery cursors
// (AddrRecoverAfter) so healthy mailboxes keep full active PendingDelivery capacity, and restores permitted
// entries within count and encoded RPC byte budgets.
func (s *stateStore) reconcilePendingOwnership(scopeFP string, allows func(string) bool, now time.Time, maxRestoreBytes int, rules string, finalize func(func() error) error) error {
	if allows == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if finalize != nil {
		if err := finalize(nil); err != nil {
			return err
		}
	}
	cur := s.data.Scopes[scopeFP]
	if cur == nil || (len(cur.PendingDelivery) == 0 && len(cur.ParkedPending) == 0 && cur.ParkedOverflowCount == 0 && len(cur.ParkedBlockedAddrs) == 0) {
		return nil
	}

	next := cloneScopeState(cur)
	rulesCost := encodedRulesCost(rules)
	var active []storedInboxEntry
	activeSeen := make(map[int64]struct{}, len(next.PendingDelivery)+len(next.ParkedPending))
	activeBytes := 256
	var newParked []storedInboxEntry

	for _, item := range next.PendingDelivery {
		if _, dup := activeSeen[item.MessageID]; dup {
			continue
		}
		if allows(item.Address) {
			activeSeen[item.MessageID] = struct{}{}
			active = append(active, item)
			activeBytes += estimateEntryRPCBytes(item, rulesCost)
		} else {
			newParked = append(newParked, item)
		}
	}

	var stillParked []storedInboxEntry
	parkedSeen := make(map[int64]struct{}, len(next.ParkedPending)+len(newParked))
	for _, item := range next.ParkedPending {
		if _, dup := activeSeen[item.MessageID]; dup {
			continue
		}
		if _, dup := parkedSeen[item.MessageID]; dup {
			continue
		}
		itemCost := estimateEntryRPCBytes(item, rulesCost)
		fitsCount := len(active) < maxPendingDeliveryKeep
		fitsBytes := maxRestoreBytes <= 0 || len(active) == 0 || activeBytes+itemCost <= maxRestoreBytes
		if allows(item.Address) && fitsCount && fitsBytes {
			activeSeen[item.MessageID] = struct{}{}
			active = append(active, item)
			activeBytes += itemCost
		} else {
			parkedSeen[item.MessageID] = struct{}{}
			stillParked = append(stillParked, item)
		}
	}

	origKnown := cur.KnownAddresses
	evictedIDs := make(map[int64]struct{})
	rollBackOverflow := func(item storedInboxEntry) {
		if _, dup := evictedIDs[item.MessageID]; dup {
			return
		}
		evictedIDs[item.MessageID] = struct{}{}
		normAddr := strings.ToLower(strings.TrimSpace(item.Address))
		if normAddr == "" {
			normAddr = "unassigned"
		}
		if next.AddrRecovery == nil {
			next.AddrRecovery = make(map[string]*addrRecoveryState)
		}
		existingCatchupKey, existingCatchup := takeAddrCatchupFold(next.AddrCatchup, normAddr)
		if existingCatchupKey != "" && len(next.AddrCatchup) == 0 {
			next.AddrCatchup = nil
		}
		hasCatchup := existingCatchup != nil && existingCatchup.Active
		wasInOrigKnown := containsStringFold(origKnown, normAddr)
		rec := next.AddrRecovery[normAddr]
		evictLower := max(0, item.MessageID-1)
		var unfinishedSweep bool
		if rec != nil && rec.Active {
			// Preserve an active recovery's original mode (missing-only stays false across
			// repeated ownership losses even though KnownAddresses already removed normAddr),
			// unless a genuine unfinished catchup sweep is folded in.
			unfinishedSweep = rec.FullBackfill || hasCatchup
		} else {
			// Check the pre-eviction KnownAddresses snapshot so multiple overflow items for the
			// same address in one pass retain the same initial mode.
			unfinishedSweep = !wasInOrigKnown || hasCatchup
		}

		lowerBound := evictLower
		if rec != nil && rec.Active && rec.BaseAfterID < lowerBound {
			lowerBound = rec.BaseAfterID
		}
		if hasCatchup && existingCatchup.BaseAfterID < lowerBound {
			lowerBound = existingCatchup.BaseAfterID
		}
		if (rec == nil || !rec.Active) && !hasCatchup && !wasInOrigKnown {
			lowerBound = 0
		}

		if rec == nil {
			rec = &addrRecoveryState{
				Active:       true,
				BaseAfterID:  lowerBound,
				SweepPending: true,
				FullBackfill: unfinishedSweep,
			}
			next.AddrRecovery[normAddr] = rec
		} else {
			needRescan := !rec.Active || lowerBound < rec.BaseAfterID || rec.NextCursor != "" || !rec.SweepPending || unfinishedSweep
			if lowerBound < rec.BaseAfterID {
				rec.BaseAfterID = lowerBound
			}
			if needRescan {
				// Scope widened, prior scan already ended, or an unfinished catchup folded in:
				// reset cursor cleanly without forcing missing-only recovery into FullBackfill.
				rec.NextCursor = ""
				rec.SweepPending = true
			}
			if rec.Active {
				rec.FullBackfill = rec.FullBackfill || hasCatchup
			} else {
				rec.FullBackfill = unfinishedSweep
			}
			rec.Active = true
		}
		if existingCatchup != nil && existingCatchup.OriginSince != "" {
			if rec.OriginSince == "" || existingCatchup.OriginSince < rec.OriginSince {
				rec.OriginSince = existingCatchup.OriginSince
			}
		}
		rec.PendingRanges = addIDRange(rec.PendingRanges, item.MessageID)
		rec.RetryCount = 0
		rec.NextRetryAt = time.Time{}
		next.KnownAddresses = removeStringFold(next.KnownAddresses, normAddr)
	}

	if len(stillParked) > maxParkedPendingKeep {
		excess := slices.Clone(stillParked[maxParkedPendingKeep:])
		stillParked = slices.Clone(stillParked[:maxParkedPendingKeep])
		for _, item := range excess {
			rollBackOverflow(item)
		}
	}
	for _, item := range newParked {
		if _, dup := activeSeen[item.MessageID]; dup {
			continue
		}
		if _, dup := parkedSeen[item.MessageID]; dup {
			continue
		}
		if len(stillParked) < maxParkedPendingKeep {
			parkedSeen[item.MessageID] = struct{}{}
			stillParked = append(stillParked, item)
		} else {
			rollBackOverflow(item)
		}
	}
	if len(evictedIDs) > 0 {
		next.ProcessedIDs = filterOutIDSet(next.ProcessedIDs, evictedIDs)
		next.ScannedIDs = filterOutIDSet(next.ScannedIDs, evictedIDs)
	}
	recomputeParkedOverflowSummary(&next)

	next.PendingDelivery = active
	next.ParkedPending = stillParked

	if scopeSemanticallyEqual(cur, &next) {
		return nil
	}
	next.UpdatedAt = now.UTC()
	return s.commitScopeLocked(scopeFP, &next, finalize)
}

func (s *stateStore) promoteCollectedPending(scopeFP string, collectedIDs []int64, now time.Time) error {
	return s.promoteCollectedPendingWithGuard(scopeFP, collectedIDs, now, nil)
}

func (s *stateStore) promoteCollectedPendingWithGuard(scopeFP string, collectedIDs []int64, now time.Time, finalize func(func() error) error) error {
	if len(collectedIDs) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if finalize != nil {
		if err := finalize(nil); err != nil {
			return err
		}
	}
	cur := s.data.Scopes[scopeFP]
	if cur == nil || len(cur.PendingDelivery) == 0 {
		return nil
	}

	collectedSet := make(map[int64]struct{}, len(collectedIDs))
	for _, id := range collectedIDs {
		collectedSet[id] = struct{}{}
	}

	next := cloneScopeState(cur)
	remainingPending := make([]storedInboxEntry, 0, len(next.PendingDelivery))
	promoted := make([]storedInboxEntry, 0, len(next.PendingDelivery))
	for _, item := range next.PendingDelivery {
		if _, ok := collectedSet[item.MessageID]; ok {
			promoted = append(promoted, item)
		} else {
			remainingPending = append(remainingPending, item)
		}
	}
	if len(promoted) == 0 {
		return nil
	}
	next.PendingDelivery = remainingPending

	cutoff := now.Add(-maxInboxAge)
	promotedAt := now.UTC()
	merged := make([]storedInboxEntry, 0, len(promoted)+len(next.InboxItems))
	seen := make(map[int64]struct{}, len(promoted)+len(next.InboxItems))
	for _, item := range promoted {
		if _, dup := seen[item.MessageID]; dup {
			continue
		}
		seen[item.MessageID] = struct{}{}
		// Start history retention at initial promotion without altering original email timestamp At or renewing on repeats.
		if item.RetainedAt.IsZero() {
			item.RetainedAt = promotedAt
		}
		merged = append(merged, item)
	}
	for _, item := range next.InboxItems {
		retAt := historyRetentionTime(item)
		if !retAt.IsZero() && retAt.Before(cutoff) {
			continue
		}
		if _, dup := seen[item.MessageID]; dup {
			continue
		}
		seen[item.MessageID] = struct{}{}
		merged = append(merged, item)
	}
	slices.SortFunc(merged, func(a, b storedInboxEntry) int {
		if a.MessageID > b.MessageID {
			return -1
		}
		if a.MessageID < b.MessageID {
			return 1
		}
		return 0
	})
	if len(merged) > maxInboxItemsKeep {
		merged = slices.Clone(merged[:maxInboxItemsKeep])
	}
	next.InboxItems = merged

	if scopeSemanticallyEqual(cur, &next) {
		return nil
	}
	next.UpdatedAt = now.UTC()
	return s.commitScopeLocked(scopeFP, &next, finalize)
}

// listReplayableSplit returns uncollected PendingDelivery items followed by valid InboxItems replay history
// purely in memory (pending items keep strict delivery priority so older-ID catchups are never starved).
func (s *stateStore) listReplayableSplit(scopeFP string, now time.Time) (pending []storedInboxEntry, history []storedInboxEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur := s.data.Scopes[scopeFP]
	if cur == nil {
		return nil, nil
	}
	cutoff := now.Add(-maxInboxAge)

	pending = make([]storedInboxEntry, 0, len(cur.PendingDelivery))
	seen := make(map[int64]struct{}, len(cur.PendingDelivery)+len(cur.InboxItems))
	for _, item := range cur.PendingDelivery {
		if _, dup := seen[item.MessageID]; dup {
			continue
		}
		seen[item.MessageID] = struct{}{}
		pending = append(pending, item)
	}
	slices.SortFunc(pending, func(a, b storedInboxEntry) int {
		if a.MessageID > b.MessageID {
			return -1
		}
		if a.MessageID < b.MessageID {
			return 1
		}
		return 0
	})

	history = make([]storedInboxEntry, 0, len(cur.InboxItems))
	for _, item := range cur.InboxItems {
		retAt := historyRetentionTime(item)
		if !retAt.IsZero() && retAt.Before(cutoff) {
			continue
		}
		if _, dup := seen[item.MessageID]; dup {
			continue
		}
		seen[item.MessageID] = struct{}{}
		history = append(history, item)
	}
	slices.SortFunc(history, func(a, b storedInboxEntry) int {
		if a.MessageID > b.MessageID {
			return -1
		}
		if a.MessageID < b.MessageID {
			return 1
		}
		return 0
	})
	return pending, history
}

func (s *stateStore) commitScopeLocked(scopeFP string, nextScope *scopeState, finalize func(func() error) error) error {
	if finalize == nil {
		finalize = func(fn func() error) error {
			if fn == nil {
				return nil
			}
			return fn()
		}
	}
	publishInMem := func() {
		s.data.Scopes[scopeFP] = nextScope
	}
	if s.path == "" {
		if s.preFinalizeHook != nil {
			if err := s.preFinalizeHook(); err != nil {
				return err
			}
		}
		// In-memory store branch executes final check and memory publish inside the same lock section.
		return finalize(func() error {
			publishInMem()
			return nil
		})
	}
	nextData := persistedState{
		Version: stateSchemaVersion,
		Scopes:  make(map[string]*scopeState, len(s.data.Scopes)+1),
	}
	for k, v := range s.data.Scopes {
		if k == scopeFP {
			continue
		}
		nextData.Scopes[k] = v
	}
	nextData.Scopes[scopeFP] = nextScope
	return s.writeAtomicAndCommitLocked(nextData, finalize, publishInMem)
}

func (s *stateStore) writeAtomicAndCommitLocked(data persistedState, finalize func(func() error) error, publishInMem func()) error {
	encoded, err := json.MarshalIndent(data, "", "  ")
	if err != nil {
		return err
	}
	encoded = append(encoded, '\n')
	dir := filepath.Dir(s.path)
	tmp, err := os.CreateTemp(dir, ".state-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	cleanup := true
	defer func() {
		_ = tmp.Close()
		if cleanup {
			_ = os.Remove(tmpName)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		return err
	}
	if s.writeHook != nil {
		if err := s.writeHook(encoded); err != nil {
			return err
		}
	}
	if _, err := tmp.Write(encoded); err != nil {
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if s.preFinalizeHook != nil {
		if err := s.preFinalizeHook(); err != nil {
			return err
		}
	}
	rename := os.Rename
	if s.renameHook != nil {
		rename = s.renameHook
	}
	return finalize(func() error {
		if err := rename(tmpName, s.path); err != nil {
			return err
		}
		cleanup = false
		if publishInMem != nil {
			publishInMem()
		}
		return nil
	})
}

func historyRetentionTime(item storedInboxEntry) time.Time {
	if !item.RetainedAt.IsZero() {
		return item.RetainedAt
	}
	return item.At
}

func removeStringFold(list []string, target string) []string {
	if len(list) == 0 {
		return list
	}
	var out []string
	for _, s := range list {
		if !strings.EqualFold(strings.TrimSpace(s), target) {
			out = append(out, s)
		}
	}
	return out
}

func filterOutIDSet(ids []int64, drop map[int64]struct{}) []int64 {
	if len(ids) == 0 || len(drop) == 0 {
		return ids
	}
	out := make([]int64, 0, len(ids))
	for _, id := range ids {
		if _, ok := drop[id]; !ok {
			out = append(out, id)
		}
	}
	return out
}

func addIDRange(ranges []idRange, id int64) []idRange {
	if id <= 0 {
		return ranges
	}
	inserted := false
	out := make([]idRange, 0, len(ranges)+1)
	cur := idRange{Start: id, End: id}
	for _, r := range ranges {
		if r.End+1 < cur.Start {
			out = append(out, r)
			continue
		}
		if cur.End+1 < r.Start {
			if !inserted {
				out = append(out, cur)
				inserted = true
			}
			out = append(out, r)
			continue
		}
		if r.Start < cur.Start {
			cur.Start = r.Start
		}
		if r.End > cur.End {
			cur.End = r.End
		}
	}
	if !inserted {
		out = append(out, cur)
	}
	return out
}

func removeIDsWithLookup(ranges []idRange, shouldRemove func(int64) bool) []idRange {
	if len(ranges) == 0 || shouldRemove == nil {
		return ranges
	}
	var out []idRange
	for _, r := range ranges {
		curStart := r.Start
		for id := r.Start; id <= r.End; id++ {
			if shouldRemove(id) {
				if curStart < id {
					out = append(out, idRange{Start: curStart, End: id - 1})
				}
				curStart = id + 1
			}
		}
		if curStart <= r.End {
			out = append(out, idRange{Start: curStart, End: r.End})
		}
	}
	return out
}

func countIDRanges(ranges []idRange) int {
	total := 0
	for _, r := range ranges {
		if r.End >= r.Start {
			total += int(r.End - r.Start + 1)
		}
	}
	return total
}

func hasIDInRanges(ranges []idRange, id int64) bool {
	for _, r := range ranges {
		if id >= r.Start && id <= r.End {
			return true
		}
		if id < r.Start {
			return false
		}
	}
	return false
}

func containsStringFold(list []string, target string) bool {
	t := strings.TrimSpace(target)
	for _, s := range list {
		if strings.EqualFold(strings.TrimSpace(s), t) {
			return true
		}
	}
	return false
}

func takeAddrCatchupFold(m map[string]*catchupState, normAddr string) (string, *catchupState) {
	if len(m) == 0 {
		return "", nil
	}
	for k, v := range m {
		if strings.EqualFold(strings.TrimSpace(k), normAddr) {
			delete(m, k)
			return k, v
		}
	}
	return "", nil
}

func recomputeParkedOverflowSummary(sc *scopeState) {
	if sc == nil {
		return
	}
	total := 0
	var addrs []string
	for a, rec := range sc.AddrRecovery {
		if rec == nil || !rec.Active {
			continue
		}
		cnt := countIDRanges(rec.PendingRanges)
		if cnt > 0 || rec.SweepPending {
			total += cnt
			norm := strings.ToLower(strings.TrimSpace(a))
			if norm != "" {
				addrs = append(addrs, norm)
			}
		}
	}
	slices.Sort(addrs)
	sc.ParkedOverflowCount = total
	sc.ParkedBlockedAddrs = addrs
}

type recoveryStatusSummary struct {
	HasAwaiting     bool
	RecoveringAddrs []string
	RecoveringCount int
	MissingAddrs    []string
	MissingCount    int
}

func summarizeRecoveryStatus(sc scopeState, allows func(string) bool) recoveryStatusSummary {
	var out recoveryStatusSummary
	for a, rec := range sc.AddrRecovery {
		if rec == nil || !rec.Active {
			continue
		}
		cnt := countIDRanges(rec.PendingRanges)
		if cnt == 0 && !rec.SweepPending {
			continue
		}
		norm := strings.ToLower(strings.TrimSpace(a))
		if norm == "" {
			norm = a
		}
		if allows == nil || !allows(norm) {
			out.HasAwaiting = true
		} else if rec.RetryCount > 0 {
			out.MissingAddrs = append(out.MissingAddrs, norm)
			out.MissingCount += cnt
		} else {
			out.RecoveringAddrs = append(out.RecoveringAddrs, norm)
			out.RecoveringCount += cnt
		}
	}
	if !out.HasAwaiting {
		for _, item := range sc.ParkedPending {
			if allows == nil || !allows(item.Address) {
				out.HasAwaiting = true
				break
			}
		}
	}
	slices.Sort(out.RecoveringAddrs)
	slices.Sort(out.MissingAddrs)
	return out
}

func formatRecoveryNotices(sum recoveryStatusSummary) []string {
	var lines []string
	if sum.HasAwaiting {
		lines = append(lines,
			"Uncollected items from unassigned mailbox(es) are preserved offline or on recovery cursors awaiting mailbox re-authorization (recovery depends on upstream /v1/messages retention).",
		)
	}
	if len(sum.RecoveringAddrs) > 0 {
		lines = append(lines, fmt.Sprintf(
			"Actively recovering %d overflow item(s) for [%s] from upstream /v1/messages cursor (scan in progress; depends on upstream /v1/messages retention).",
			sum.RecoveringCount, strings.Join(sum.RecoveringAddrs, ", "),
		))
	}
	if len(sum.MissingAddrs) > 0 {
		lines = append(lines, fmt.Sprintf(
			"Retrying recovery for %d missing overflow item(s) on [%s] after bounded backoff (last upstream scan ended without returning them; depends on upstream /v1/messages retention).",
			sum.MissingCount, strings.Join(sum.MissingAddrs, ", "),
		))
	}
	return lines
}

func encodedRulesCost(rules string) int {
	rulesBytes := len(rules)
	if rawRules, err := json.Marshal(rules); err == nil {
		rulesBytes = len(rawRules)
	}
	return rulesBytes
}

func estimateEntryRPCBytes(entry storedInboxEntry, rulesCost int) int {
	raw, err := json.Marshal(entry)
	if err != nil {
		return rulesCost + 256
	}
	return len(raw) + rulesCost + 256
}

func trimIDsBelowWatermark(ids []int64, afterID int64, capBelow int) []int64 {
	var aboveAfter []int64
	var atOrBelow []int64
	for _, id := range ids {
		if id > afterID {
			aboveAfter = append(aboveAfter, id)
		} else {
			atOrBelow = append(atOrBelow, id)
		}
	}
	if len(atOrBelow) > capBelow {
		atOrBelow = slices.Clone(atOrBelow[len(atOrBelow)-capBelow:])
	}
	return append(atOrBelow, aboveAfter...)
}
