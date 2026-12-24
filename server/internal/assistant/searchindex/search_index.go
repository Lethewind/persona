package searchindex

import (
	"context"
	"errors"
	"sort"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/aisearch"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/spaceborrow"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The chat search index (#6282, docs/design/proposals/assistant-search.md "Keeping it current"): every assistant
// conversation's messages (Conversations), read after each one's cursor into db.SearchItemRow. A sweep reads the
// ones whose rev moved (a working one at most every searchWorkingEvery, new ones newest first); a rewritten transcript
// is read from the start, a failed read waits searchRetryAfter, one gone for searchGoneAfter leaves, a reset rereads.

// searchStore is what the index keeps in the database; a store without it has no index (search answers titles only).
type searchStore interface {
	SearchCursors(ctx context.Context) ([]db.SearchCursorRow, error)
	PutSearchItems(ctx context.Context, machine, session, history string, afterSeq int, items []db.SearchItemRow, reset bool) error
	DropSearchConversation(ctx context.Context, machine, session string) error
	SearchAssistantItems(ctx context.Context, machines, sessions, words []string, perConversation int) ([]db.SearchHitRow, error)
	SearchReset(ctx context.Context) (int64, error)
	PurgeSearch(ctx context.Context) error
}

var _ searchStore = (*db.DB)(nil)

const (
	searchIdle         = 30 * time.Second // the sweep without a wake-up
	searchMinGap       = time.Second      // between two sweeps, however often woken
	searchWorkingEvery = 5 * time.Second  // a working conversation is read at most this often
	searchRecheckBatch = 12               // restart rechecks per sweep before yielding for live updates
	searchRetryAfter   = time.Minute      // a conversation whose read failed (its computer offline) waits this long
	searchGoneAfter    = 24 * time.Hour   // a conversation absent from the list this long leaves the index
	searchPagesPerRun  = 400              // pages of about 500 items one read takes at most before the next sweep
	searchPageLimit    = 500              // >= 200 so devices/read_priority marks incremental after_seq reads as backfill
	searchCallTimeout  = 30 * time.Second
)

// searchKey is one conversation, by its computer and its id.
type searchKey struct{ machine, session string }

// searchCursor is how far the index has read a conversation: its history and the last seq read.
type searchCursor struct {
	history  string
	afterSeq int
	// reconcilePending keeps a verified history/raw-tail change dirty until a page write persists it.
	reconcilePending bool
}

// searchPage is a session.items answer read after a seq.
type searchPage struct {
	Items          []proto.Item `json:"items"`
	MoreAfter      bool         `json:"more_after"`
	History        string       `json:"history"`
	CommittedToSeq *int         `json:"committed_to_seq"` // live projected items follow it: read them once exported
}

type searchIndex struct {
	mu             sync.Mutex
	loaded         bool
	reset          int64 // the resets' count its cursors are from (db.SearchReset)
	rebuild        bool  // building into the staged generation while the live generation keeps serving searches
	rebuildGen     string
	cursors        map[searchKey]searchCursor
	prefix         map[searchKey]string               // each conversation's rolling prefix hash through its indexed rows
	verify         map[searchKey]*verifyState         // resumable prefix verification checkpoints across yields
	verifyBytes    int64                              // estimated heap bytes currently retained across verify checkpoints
	verifyTouchSeq uint64                             // monotonic touch order for evicting verify checkpoints under cap
	verifyMaxBytes int64                              // optional test override for the global verifyState byte cap
	frozen         map[searchKey]frozenPrefix         // the frozen segments under each cursor's history (frozen_prefix.go)
	readRev        map[searchKey]int64                // each conversation's searchVersion when it was last read through
	missingRev     map[searchKey]int64                // each conversation's searchVersion when its transcript was found missing
	readAt         map[searchKey]time.Time            // when it was last read
	retry          map[searchKey]time.Time            // a failed read waits until then
	refusal        map[searchKey]searchRefusal        // no timed retries for deterministic refusals
	gone           map[searchKey]time.Time            // since when it has been missing from the list
	book           conversationhistory.Book[struct{}] // the manager's own past the live list's week (#25046)
	wakeDiff       conversationhistory.SessionWakeTracker
	wake           chan struct{}
	foreground     int       // interactive history reads in flight; background indexing yields while > 0
	pressureUntil  time.Time // background indexing yields until then after a saturated/timed-out write
	pressureCheck  func(context.Context) bool
	// Pacing overrides for tests; zero uses the package defaults (load.go).
	pagePace, backfillPace, rebuildPace, sweepBudgetOverride, readBudgetOverride time.Duration

	// ownerGen counts the hub's machine-ownership changes (retryOwnershipRefusals): a read started before one does not
	// set an ownership wait from its now stale refusal.
	ownerGen      uint64
	logicalGen    uint64
	refusalsDirty bool
	owners        func() conversationhistory.LogicalLookup
	// For tests: the page reader, store, clock, throttle wait, and restart-recheck batch cap.
	fetch        func(ctx context.Context, machine, session string, afterSeq int) (searchPage, error)
	store        searchStore
	now          func() time.Time
	waitGap      func(ctx context.Context, d time.Duration) error
	recheckBatch int
}

func (x *searchIndex) init() {
	if x.cursors == nil {
		x.cursors, x.readRev, x.readAt = map[searchKey]searchCursor{}, map[searchKey]int64{}, map[searchKey]time.Time{}
		x.retry, x.gone = map[searchKey]time.Time{}, map[searchKey]time.Time{}
		x.refusal = map[searchKey]searchRefusal{}
		x.prefix, x.verify = map[searchKey]string{}, map[searchKey]*verifyState{}
	}
	if x.missingRev == nil {
		x.missingRev = map[searchKey]int64{}
	}
	if x.wake == nil {
		x.wake = make(chan struct{}, 1)
	}
}

// isMachineRefusalKey reports a permanent refusal key tied to machine ownership or removal rather than a logical
// conversation segment: RetryOwnershipRefusals wakes it when the machine becomes this manager's, and logical
// conversation changes leave it alone.
func isMachineRefusalKey(key string) bool {
	return key == devicewire.RefusalOtherManager || key == assistantwire.CodeNoDevice
}

// retryOwnershipRefusals ends the waits of reads refused because another manager owned or the hub removed the machine,
// for the machines mine says are this manager's now.
// The caller holds x.mu.
func (x *searchIndex) retryOwnershipRefusals(mine map[string]bool) {
	for k, r := range x.refusal {
		if isMachineRefusalKey(r.Key) && mine[k.machine] {
			x.clearRefusal(k)
		}
	}
}

// searchDB is the index's store, nil when there is none.
func (c *Component) searchDB() searchStore {
	if c.search.store != nil {
		return c.search.store
	}
	if !c.host.StoreDurable() {
		return nil
	}
	st, _ := c.host.Store().(searchStore)
	return st
}

// Wake asks for a sweep (the nodes' session lists changed); it never blocks.
func (c *Component) Wake() {
	c.search.mu.Lock()
	c.search.init()
	wake := c.search.wake
	c.search.mu.Unlock()
	select {
	case wake <- struct{}{}:
	default:
	}
}

func searchWakeCandidate(c proto.Session) bool {
	return c.SessionID != "" && !c.IsDeleted() && !c.IsAssistantSubagent() && (c.Assistant || c.PaneID == "")
}

// ObserveSessions wakes the index sweep only when machine's listed conversations changed in membership,
// revision, tail update time, archive/assistant/offline/logical state, or a turn ended.
func (c *Component) ObserveSessions(machine string, list []proto.Session) bool {
	if !c.search.wakeDiff.Observe(machine, list, searchWakeCandidate) {
		return false
	}
	c.Wake()
	return true
}

// ForgetMachine drops a formally removed machine's wake-diff snapshot.
func (c *Component) ForgetMachine(machine string) {
	c.search.wakeDiff.Forget(machine)
}

// pruneRemovedWakeMachines drops wake-diff snapshots for machines absent from a complete hub device
// inventory (devices and others), retaining snapshots for ordinary offline machines and whenever the
// inventory is incomplete or unavailable.
func (s *Component) pruneRemovedWakeMachines(ctx context.Context) {
	if !s.search.wakeDiff.HasMachines() {
		return
	}
	if removed := s.removedMachineLookup(ctx); removed != nil {
		s.search.wakeDiff.RetainMachines(func(machine string) bool { return !removed(machine) })
	}
}

// ForgetRefusals rechecks logical ownership after a structural logical clear, unbind or segment change.
func (c *Component) ForgetRefusals() {
	c.search.mu.Lock()
	c.search.logicalGen++
	for k, r := range c.search.refusal {
		// A global invalidation need not concern this segment. Compare known owners on the next sweep.
		if !isMachineRefusalKey(r.Key) && !r.OwnerKnown {
			c.search.clearRefusal(k)
		}
	}
	c.search.mu.Unlock()
}

// RetryOwnershipRefusals reads again at once what another manager's machine refused, for each such machine owns says is
// this manager's now (a machine may have changed hands). A machine still another manager's keeps its wait, so a
// change that moved nothing costs nothing. owns is asked without the index's lock held.
func (c *Component) RetryOwnershipRefusals(owns func(machine string) bool) {
	c.search.mu.Lock()
	c.search.ownerGen++ // a read already out brings back a refusal from before this change
	refused := map[string]bool{}
	for k, r := range c.search.refusal {
		if isMachineRefusalKey(r.Key) {
			refused[k.machine] = false
		}
	}
	c.search.mu.Unlock()
	mine := map[string]bool{}
	for m := range refused {
		if owns(m) {
			mine[m] = true
		}
	}
	if len(mine) == 0 {
		return
	}
	c.search.mu.Lock()
	c.search.init()
	c.search.retryOwnershipRefusals(mine)
	c.search.mu.Unlock()
	c.Wake()
}

// Loop keeps the index current until ctx ends.
func (c *Component) Loop(ctx context.Context) {
	ctx = db.Background(ctx)
	if c.searchDB() == nil {
		return
	}
	c.search.mu.Lock()
	c.search.init()
	wake := c.search.wake
	c.search.mu.Unlock()
	for {
		next := c.searchSweep(ctx)
		t := time.NewTimer(min(next, searchIdle))
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-wake:
			t.Stop()
		case <-t.C:
		}
		select { // at most one sweep a second, however busy the lists are
		case <-ctx.Done():
			return
		case <-time.After(searchMinGap):
		}
	}
}

// searchLoad reads the cursors once, and after that the resets' count at each sweep: when the index was reset under
// it, it starts an online staged rebuild (when the store supports one) or falls back to the legacy empty-and-reread
// path of a plain test store. False while the database cannot be read.
func (c *Component) searchLoad(ctx context.Context, st searchStore) bool {
	// The count before the cursors: a reset between the two is seen at the next sweep.
	reset, err := st.SearchReset(ctx)
	if err != nil {
		c.host.Logf("assistant: search index: read the resets: %v", err)
		return false
	}
	c.search.mu.Lock()
	loaded, was := c.search.loaded, c.search.reset
	c.search.mu.Unlock()
	if loaded && reset == was {
		return true
	}
	if ist, ok := st.(indexStore); ok {
		if !c.searchLoadIncremental(ctx, st, ist, reset, loaded) {
			return false
		}
	} else if !c.searchLoadLegacy(ctx, st, reset, loaded) {
		return false
	}
	c.restoreRefusals(ctx, reset)
	return true
}

// searchLoadLegacy is the old whole-index reset for a test store without staged generations.
func (c *Component) searchLoadLegacy(ctx context.Context, st searchStore, reset int64, loaded bool) bool {
	if loaded {
		// What it wrote since the reset went on from cursors from before it: that goes too, or those conversations
		// would keep a cursor past messages the index no longer has.
		if err := st.PurgeSearch(ctx); err != nil {
			c.host.Logf("assistant: search index: empty it after a reset: %v", err)
			return false
		}
		c.host.Logf("assistant: search index: emptied (search-reindex): reading every conversation again")
	}
	rows, err := st.SearchCursors(ctx) // none after a reset
	if err != nil {
		c.host.Logf("assistant: search index: read cursors: %v", err)
		return false
	}
	for _, r := range rows {
		deleted, err := c.host.ConversationDeleted(ctx, r.MachineID, r.SessionID)
		if err != nil {
			return false
		}
		if deleted {
			if err := c.dropSearchIndex(ctx, st, r.MachineID, r.SessionID); err != nil {
				return false
			}
		}
	}
	c.host.DeletionFence().Lock()
	defer c.host.DeletionFence().Unlock()
	c.search.mu.Lock()
	defer c.search.mu.Unlock()
	c.search.cursors, c.search.readRev, c.search.readAt, c.search.retry, c.search.refusal, c.search.gone = nil, nil, nil, nil, nil, nil
	c.search.init()
	c.search.prefix, c.search.rebuild, c.search.rebuildGen = map[searchKey]string{}, false, ""
	c.search.clearVerifyLocked()
	for _, r := range rows {
		if c.host.ConversationAvailable(ctx, r.MachineID, r.SessionID) != nil {
			continue
		}
		c.search.cursors[searchKey{r.MachineID, r.SessionID}] = searchCursor{history: r.History, afterSeq: r.AfterSeq}
		c.search.prefix[searchKey{r.MachineID, r.SessionID}] = r.PrefixHash
	}
	c.search.loaded, c.search.reset = true, reset
	return true
}

// searchNow returns the current time, using the test clock when configured.
func (c *Component) searchNow() time.Time {
	c.search.mu.Lock()
	fn := c.search.now
	c.search.mu.Unlock()
	if fn != nil {
		return fn()
	}
	return time.Now()
}

// searchWaitGap pauses for a background throttle interval unless ctx ends or a test hook overrides it.
func (c *Component) searchWaitGap(ctx context.Context, d time.Duration) error {
	c.search.mu.Lock()
	fn := c.search.waitGap
	c.search.mu.Unlock()
	if fn != nil {
		return fn(ctx, d)
	}
	return pace(ctx, d)
}

// searchRecheckLimit returns the maximum number of restart rechecks handled in one sweep.
func (c *Component) searchRecheckLimit() int {
	c.search.mu.Lock()
	limit := c.search.recheckBatch
	c.search.mu.Unlock()
	if limit > 0 {
		return limit
	}
	return searchRecheckBatch
}

// searchSweep reads the conversations that changed and says how soon to look again.
func (s *Component) searchSweep(ctx context.Context) time.Duration {
	if s.paused(ctx) {
		return s.yieldNext()
	}
	st := s.searchDB()
	if st == nil || !s.searchLoad(ctx, st) {
		return searchRetryAfter
	}
	defer s.saveRefusals(ctx)
	s.pruneRemovedWakeMachines(ctx)
	staging := s.staging()
	list, _ := s.Conversations(ctx)
	var owners conversationhistory.LogicalLookup
	if s.search.owners != nil {
		owners = s.search.owners()
	}
	now := s.searchNow()
	sweepStart := time.Now()
	type due struct {
		c       proto.Session
		cur     searchCursor
		backup  bool // not read yet: the initial backfill
		recheck bool // cursor loaded before this process verified its version (restart recheck)
		gen     uint64
	}
	var todo []due
	next := searchIdle
	s.search.mu.Lock()
	s.search.init()
	logicalGen := s.search.logicalGen
	listed := map[searchKey]bool{}
	for _, c := range list {
		k := searchKey{c.MachineID, c.SessionID}
		listed[k] = true
		delete(s.search.gone, k)
		cur, read := s.search.cursors[k]
		ver := searchVersion(c)
		lastRev, seen := s.search.readRev[k]
		if read && seen && lastRev == ver {
			continue
		}
		// A transcript found missing at this version stays missing until the version changes; the two-value lookup
		// keeps an unvisited conversation (version 0) from being mistaken for a missing one.
		if rev, missing := s.search.missingRev[k]; missing && rev == ver {
			continue
		}
		if r, ok := s.search.refusal[k]; ok {
			if isMachineRefusalKey(r.Key) || (r.Version == ver && r.sameOwner(owners, k)) {
				continue
			}
			s.search.clearRefusal(k)
		}
		if at, ok := s.search.retry[k]; ok && now.Before(at) {
			next = min(next, at.Sub(now))
			continue
		}
		if c.Status == proto.StatusWorking {
			if wait := searchWorkingEvery - now.Sub(s.search.readAt[k]); wait > 0 {
				next = min(next, wait)
				continue
			}
		}
		todo = append(todo, due{
			c:       c,
			cur:     cur,
			backup:  !read,
			recheck: read && !seen,
			gen:     s.search.ownerGen,
		})
	}
	cursorKeys := make([]searchKey, 0, len(s.search.cursors))
	for k := range s.search.cursors {
		cursorKeys = append(cursorKeys, k)
	}
	s.search.mu.Unlock()

	deletedKeys := s.deletedSearchKeys(ctx, cursorKeys)

	// Permanent deletions leave immediately, even with an empty inventory.
	// Ordinary missing chats keep the grace period: the computer may be offline.
	var drop []searchKey
	if len(cursorKeys) > 0 {
		s.search.mu.Lock()
		for _, k := range cursorKeys {
			if _, ok := s.search.cursors[k]; !ok {
				continue
			}
			if deletedKeys[k] {
				drop = append(drop, k)
				continue
			}
			if len(list) == 0 || listed[k] {
				continue
			}
			since, ok := s.search.gone[k]
			if !ok {
				s.search.gone[k] = now
			} else if now.Sub(since) >= searchGoneAfter {
				drop = append(drop, k)
			}
		}
		s.search.mu.Unlock()
	}

	for _, k := range drop {
		if err := s.dropSearchIndex(ctx, st, k.machine, k.session); err != nil {
			s.host.Logf("assistant: search index: drop a conversation: %v", err)
			continue
		}
	}
	// Live changes first (already verified in this process), then restart rechecks and initial backfills,
	// each ordered by most recently updated first.
	sort.SliceStable(todo, func(i, j int) bool {
		bgI := todo[i].backup || todo[i].recheck
		bgJ := todo[j].backup || todo[j].recheck
		if bgI != bgJ {
			return !bgI
		}
		return todo[i].c.UpdatedAt.After(todo[j].c.UpdatedAt)
	})
	yielded, budgetStopped, hadError := false, false, false
	var removedChecked bool
	var removedLookup func(string) bool
	machineRemoved := func(machine string) bool {
		if !removedChecked {
			removedChecked = true
			removedLookup = s.removedMachineLookup(ctx)
		}
		return removedLookup != nil && removedLookup(machine)
	}
	recheckLimit := s.searchRecheckLimit()
	recheckDone := 0
	for _, d := range todo {
		if ctx.Err() != nil {
			return next
		}
		if time.Since(sweepStart) >= s.sweepBudgetDuration() {
			budgetStopped = true
			break
		}
		if d.recheck {
			if recheckDone >= recheckLimit {
				next = min(next, searchBackfillGap)
				continue
			}
			if recheckDone > 0 {
				if err := s.searchWaitGap(ctx, searchBackfillGap); err != nil {
					return next
				}
			}
			recheckDone++
		}
		k := searchKey{d.c.MachineID, d.c.SessionID}
		cur, done, err := s.searchReadCursor(ctx, st, d.c, d.cur, d.backup || d.recheck, !d.backup)
		doneAt := s.searchNow()
		if err != nil && errors.Is(err, db.ErrSearchRebuildStale) {
			// A staged write/prune was fenced because a newer rebuild/reset/swap replaced the generation. Drop the
			// loaded view so the next sweep reloads the current generation and its cursors instead of retrying stale.
			s.host.Logf("assistant: search index: staged write refused: rebuild generation changed; reloading")
			s.search.mu.Lock()
			s.search.loaded = false
			s.search.rebuild, s.search.rebuildGen = false, ""
			s.search.mu.Unlock()
			next = 0
			hadError = true
			break
		}
		var failClass int
		var failRefusal string
		if err != nil && !errors.Is(err, errSearchYielded) && !errors.Is(err, errSearchBudget) {
			failClass, failRefusal = conversationhistory.ClassifyReadFailure(err)
			if failClass == conversationhistory.ReadFailureTransient && isNoDeviceError(err) && machineRemoved(d.c.MachineID) {
				failClass, failRefusal = conversationhistory.ReadFailurePermanent, assistantwire.CodeNoDevice
			}
		}
		s.host.DeletionFence().Lock()
		if s.host.ConversationAvailable(ctx, k.machine, k.session) != nil {
			s.host.DeletionFence().Unlock()
			continue
		}
		s.search.mu.Lock()
		if cur != d.cur || (err == nil && d.backup) {
			s.search.cursors[k] = cur
		}
		if err == nil {
			delete(s.search.retry, k)
			delete(s.search.missingRev, k)
			s.search.readAt[k] = doneAt
			if done {
				s.search.readRev[k] = searchVersion(d.c)
			}
		} else if errors.Is(err, errSearchYielded) {
			// A foreground read or database pressure paused background work: keep the persisted checkpoint and come
			// back after the pause, without treating it as a failure or adding a retry wait.
			yielded = true
		} else if errors.Is(err, errSearchBudget) {
			budgetStopped = true
		} else if ctx.Err() == nil {
			hadError = true
			switch failClass {
			case conversationhistory.ReadFailureMissing: // no transcript: not again until it changes
				ver := searchVersion(d.c)
				s.search.missingRev[k] = ver
				if !s.search.rebuild {
					s.search.cursors[k], s.search.readRev[k] = cur, ver
				} else {
					// A missing transcript proves nothing about the staged generation: keep it out of the caught-up
					// set even if an earlier page updated its cursor, so the swap discards its partial stage rows and
					// preserves its complete live index.
					delete(s.search.readRev, k)
				}
				delete(s.search.retry, k)
			case conversationhistory.ReadFailurePermanent:
				r := searchRefusal{Key: failRefusal, Version: searchVersion(d.c)}
				if isMachineRefusalKey(failRefusal) {
					if d.gen != s.search.ownerGen {
						break
					}
				} else {
					if logicalGen != s.search.logicalGen {
						break
					}
					r.Owner, r.Epoch, r.OwnerKnown = refusalOwner(owners, k)
				}
				// Expected visibility boundaries are silent and have no retry deadline.
				delete(s.search.retry, k)
				s.search.refusal[k] = r
				s.search.refusalsDirty = true
			default: // offline, timeout, moved history and other transient failures keep the ordinary retry
				s.search.retry[k] = doneAt.Add(searchRetryAfter)
				s.host.Logf("assistant: search index: read a conversation on %s: %v", d.c.MachineID, err)
			}
		}
		s.search.mu.Unlock()
		s.host.DeletionFence().Unlock()
		if err == nil && !done {
			if d.recheck {
				next = min(next, searchBackfillGap)
			} else {
				next = 0 // more to read: come back at once
			}
		}
		if yielded {
			next = min(next, s.yieldNext())
			break
		}
		if budgetStopped {
			next = 0
			break
		}
	}
	if budgetStopped {
		next = 0
	}
	if staging && !yielded && !budgetStopped && !hadError && ctx.Err() == nil && !s.paused(ctx) {
		if caughtUp, ok := s.caughtUpKeys(list); ok {
			if err := s.swapStaged(ctx, st, caughtUp); err != nil {
				s.host.Logf("assistant: search index: swap staged rebuild: %v", err)
				if errors.Is(err, db.ErrSearchRebuildStale) {
					next = 0 // reload the newer generation now
				} else {
					next = min(next, s.yieldNext())
				}
			}
		}
	}
	return next
}

// deletedSearchKeys resolves which snapshot cursor keys appear in the cached
// deletion ledger without holding c.search.mu or issuing per-cursor DB queries.
func (c *Component) deletedSearchKeys(ctx context.Context, keys []searchKey) map[searchKey]bool {
	if len(keys) == 0 {
		return nil
	}
	deletedNow := c.host.DeletionLedger(ctx)
	if deletedNow == nil {
		return nil
	}
	var deleted map[searchKey]bool
	for _, k := range keys {
		if deletedNow(k.machine, k.session) {
			if deleted == nil {
				deleted = map[searchKey]bool{}
			}
			deleted[k] = true
		}
	}
	return deleted
}

// searchRead reads a conversation's messages after its cursor into the index, page by page; done: it reached the end.
func (s *Component) searchRead(ctx context.Context, st searchStore, c proto.Session, cur searchCursor, backfill bool) (searchCursor, bool, error) {
	return s.searchReadCursor(ctx, st, c, cur, backfill, cur != (searchCursor{}))
}

func (s *Component) searchReadCursor(ctx context.Context, st searchStore, c proto.Session, cur searchCursor, backfill, hasCursor bool) (searchCursor, bool, error) {
	if ist, ok := st.(indexStore); ok {
		return s.searchReadIncrementalCursor(ctx, st, ist, c, cur, backfill, hasCursor)
	}
	return s.searchReadLegacyCursor(ctx, st, c, cur, backfill, hasCursor)
}

// searchReadLegacy is the old page reader for a test store without incremental or staged support.
func (s *Component) searchReadLegacy(ctx context.Context, st searchStore, c proto.Session, cur searchCursor, backfill bool) (searchCursor, bool, error) {
	return s.searchReadLegacyCursor(ctx, st, c, cur, backfill, cur != (searchCursor{}))
}

func (s *Component) searchReadLegacyCursor(ctx context.Context, st searchStore, c proto.Session, cur searchCursor, backfill, hasCursor bool) (searchCursor, bool, error) {
	reset := false
	var resetFrom searchCursor // the durable cursor to keep until the replacement's reset write succeeds
	for range searchPagesPerRun {
		if err := s.host.ConversationAvailable(ctx, c.MachineID, c.SessionID); err != nil {
			if reset {
				return resetFrom, false, err
			}
			return cur, false, err
		}
		page, err := s.searchFetch(ctx, c.MachineID, c.SessionID, cur.afterSeq)
		if err != nil {
			if errors.Is(err, db.ErrConversationHistoryChanged) {
				// The history moved under every try of the read, so the cursor may be from its earlier numbering.
				// The next read starts over; the page that brings the new history clears the old one's rows.
				cur.afterSeq = 0
			}
			if reset {
				return resetFrom, false, err
			}
			return cur, false, err
		}
		if !reset && cur.history != "" && page.History != "" && page.History != cur.history {
			// the transcript was replaced or rewritten: its seqs start over, and so does the index of it
			resetFrom = cur
			cur, reset = searchCursor{history: page.History}, true
			continue
		}
		// A turn that holds a private space's one-time borrow is never indexed (spaceborrow, #29609); the cursor still
		// moves past it.
		items := spaceborrow.Without(c.SessionID, page.Items)
		rows, _, _ := aisearch.IndexRows(items, page.CommittedToSeq)
		last, live := searchMark(page.Items, page.CommittedToSeq)
		after := max(cur.afterSeq, last)
		history := page.History
		if history == "" {
			history = cur.history
		}
		skipWrite := hasCursor && !reset && len(rows) == 0 && after == cur.afterSeq && history == cur.history
		if !skipWrite {
			s.host.DeletionFence().Lock()
			err = s.host.ConversationAvailable(ctx, c.MachineID, c.SessionID)
			if err == nil {
				writeCtx, cancel := context.WithTimeout(ctx, searchCallTimeout)
				if err = st.PutSearchItems(writeCtx, c.MachineID, c.SessionID, history, after, rows, reset); err == nil { // the owner's lines join their queue under the same fence
					s.host.OwnerLines(writeCtx, c, rows, items)
				}
				cancel()
			}
			s.host.DeletionFence().Unlock()
			if err != nil {
				if reset {
					return resetFrom, false, err
				}
				return cur, false, err
			}
			hasCursor = true
		}
		cur, reset = searchCursor{history: history, afterSeq: after}, false
		if !page.MoreAfter || len(page.Items) == 0 || live {
			return cur, true, nil
		}
		if backfill {
			if err := s.searchWaitGap(ctx, searchBackfillGap); err != nil {
				return cur, false, err
			}
		}
	}
	return cur, false, nil
}

// searchMark is the last and live of aisearch.IndexRows over a whole page, skipped turns included, without building
// its rows: last is the highest committed seq, live whether any item is past committed.
func searchMark(items []proto.Item, committed *int) (last int, live bool) {
	for _, it := range items {
		if committed != nil && it.Seq > *committed {
			live = true
			continue
		}
		last = max(last, it.Seq)
	}
	return last, live
}

// isNoDeviceError reports a bare no_device read failure (either the assistantwire sentinel or an unmapped RPC error).
func isNoDeviceError(err error) bool {
	if errors.Is(err, assistantwire.ErrNoDevice) {
		return true
	}
	var re *rpc.Error
	return errors.As(err, &re) && re.Code == assistantwire.CodeNoDevice
}

// removedMachineLookup reads the hub's machine inventory once per sweep when a bare no_device failure occurs.
// Only a complete inventory proves a machine ID in neither devices nor others (pending, absorbed, or another manager's)
// has been removed; an incomplete list or failed call returns nil so not-yet-known machines stay on transient retry.
func (c *Component) removedMachineLookup(ctx context.Context) func(string) bool {
	callCtx, cancel := context.WithTimeout(ctx, searchCallTimeout)
	defer cancel()
	var res struct {
		Devices  []assistantwire.Device `json:"devices"`
		Complete bool                   `json:"complete"`
		Others   []string               `json:"others"`
	}
	if err := c.host.Call(WithBackgroundCall(callCtx), assistantwire.DeviceAll, assistantwire.DeviceDevicesList, map[string]any{}, &res); err != nil || !res.Complete {
		return nil
	}
	known := make(map[string]bool, len(res.Devices)+len(res.Others))
	for _, d := range res.Devices {
		if d.ID != "" {
			known[d.ID] = true
		}
	}
	for _, id := range res.Others {
		if id != "" {
			known[id] = true
		}
	}
	return func(machine string) bool {
		return machine != "" && !known[machine]
	}
}

// searchFetch is one page of a conversation's items after a seq: unfolded, without image data.
func (c *Component) searchFetch(ctx context.Context, machine, session string, afterSeq int) (searchPage, error) {
	if f := c.search.fetch; f != nil {
		return f(ctx, machine, session, afterSeq)
	}
	ctx, cancel := context.WithTimeout(ctx, searchCallTimeout)
	defer cancel()
	var p searchPage
	err := c.host.Call(WithBackgroundCall(ctx), machine, assistantwire.DeviceSessionItems, map[string]any{
		"session_id":  session,
		"after_seq":   afterSeq,
		"limit":       searchPageLimit,
		"lazy_images": true,
	}, &p)
	return p, err
}

func searchVersion(c proto.Session) int64 { return aisearch.SessionVersion(c) }

// Conversations: what the index reads and a search looks in, "All chats" and the manager's older ones (#25046).
func (c *Component) Conversations(ctx context.Context) ([]proto.Session, string) {
	list, main := c.host.Conversations(ctx)
	aisearch.FillMachineID(list, c.host.MachineID(ctx))
	st, _ := c.host.Store().(conversationhistory.BookStore)
	return c.search.book.Sessions(ctx, st, list, c.searchDeletedEntry), main
}

// searchDeletedEntry is searchDeleted as the book asks it.
func (c *Component) searchDeletedEntry(ctx context.Context, machine, id string) (struct{}, bool, error) {
	deleted, err := c.host.ConversationDeleted(ctx, machine, id)
	return struct{}{}, deleted, err
}

// searchProgress is how many of list are indexed (read at least once).
func (s *Component) searchProgress(list []proto.Session) int {
	s.search.mu.Lock()
	defer s.search.mu.Unlock()
	n := 0
	for _, c := range list {
		if _, ok := s.search.cursors[searchKey{c.MachineID, c.SessionID}]; ok {
			n++
		}
	}
	return n
}
