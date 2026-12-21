package node

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/agy"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/compactbeforeinput"
	"github.com/nwverse/persona/server/internal/proto"
)

// agyIdleCompactMaxConcurrent bounds how many automatic idle compactions can run concurrently across a node
// so a cold start or periodic sweep does not spawn an unbounded storm of Antigravity ACP workers at once.
var agyIdleCompactMaxConcurrent = 2

func (n *Node) tryAcquireAgyIdleSlot() bool {
	max := agyIdleCompactMaxConcurrent
	if max <= 0 {
		max = 1
	}
	n.agyIdleMu.Lock()
	defer n.agyIdleMu.Unlock()
	if n.agyIdleInFlight >= max {
		return false
	}
	n.agyIdleInFlight++
	return true
}

func (n *Node) releaseAgyIdleSlot() {
	n.agyIdleMu.Lock()
	if n.agyIdleInFlight > 0 {
		n.agyIdleInFlight--
	}
	n.agyIdleMu.Unlock()
}

func (n *Node) agyNow() time.Time {
	n.agyIdleMu.Lock()
	clock := n.agyIdleClock
	n.agyIdleMu.Unlock()
	if clock != nil {
		return clock()
	}
	return time.Now()
}

type agyIdleUncompactableState struct {
	RowUpdatedAt time.Time `json:"row_updated_at,omitzero"`
}

type agyIdleCompactedState struct {
	RowUpdatedAt time.Time `json:"row_updated_at,omitzero"`
}

type agyIdleState struct {
	host               *runtimeConn
	gen                uint64
	attemptToken       uint64
	warmAttempt        bool
	safeIdleSince      time.Time
	warmIdleSince      time.Time
	lastRowTime        time.Time
	lastTokens         int
	attempted          bool
	compactedRowAt     time.Time
	lastAttempt        time.Time
	failures           int // failed attempts in a row, for agy.RetryDelay
	uncompactable      bool
	uncompactableRowAt time.Time
}

type agyIdleAttempt struct {
	quota             compactbeforeinput.AgyQuotaPermit
	token             uint64
	previousAttempted bool
	previousAt        time.Time
	previousWarm      bool
}

func (n *Node) persistedAgyIdleUncompactable(id string) (time.Time, bool) {
	if n.state == nil || id == "" {
		return time.Time{}, false
	}
	st, ok := n.state.get(id)
	if !ok || st.AgyIdleUncompactable == nil {
		return time.Time{}, false
	}
	return st.AgyIdleUncompactable.RowUpdatedAt, true
}

func (n *Node) persistAgyIdleUncompactable(id string, rowUpdatedAt time.Time) {
	if n.state == nil || id == "" {
		return
	}
	n.state.update(id, func(v *sessionState) bool {
		if v.AgyIdleUncompactable != nil && v.AgyIdleUncompactable.RowUpdatedAt.Equal(rowUpdatedAt) {
			return false
		}
		v.AgyIdleUncompactable = &agyIdleUncompactableState{RowUpdatedAt: rowUpdatedAt}
		return true
	})
}

func (n *Node) clearPersistedAgyIdleUncompactable(id string) {
	if n.state == nil || id == "" {
		return
	}
	n.state.update(id, func(v *sessionState) bool {
		if v.AgyIdleUncompactable == nil {
			return false
		}
		v.AgyIdleUncompactable = nil
		return true
	})
}

func (n *Node) persistedAgyIdleCompacted(id string) (time.Time, bool) {
	if n.state == nil || id == "" {
		return time.Time{}, false
	}
	st, ok := n.state.get(id)
	if !ok || st.AgyIdleCompacted == nil {
		return time.Time{}, false
	}
	return st.AgyIdleCompacted.RowUpdatedAt, true
}

func (n *Node) persistAgyIdleCompacted(id string, rowUpdatedAt time.Time) {
	if n.state == nil || id == "" {
		return
	}
	n.state.update(id, func(v *sessionState) bool {
		if v.AgyIdleCompacted != nil && v.AgyIdleCompacted.RowUpdatedAt.Equal(rowUpdatedAt) {
			return false
		}
		v.AgyIdleCompacted = &agyIdleCompactedState{RowUpdatedAt: rowUpdatedAt}
		return true
	})
}

func (n *Node) clearPersistedAgyIdleCompacted(id string) {
	if n.state == nil || id == "" {
		return
	}
	n.state.update(id, func(v *sessionState) bool {
		if v.AgyIdleCompacted == nil {
			return false
		}
		v.AgyIdleCompacted = nil
		return true
	})
}

type agyIdlePruneCandidate struct {
	id    string
	host  *runtimeConn
	state *agyIdleState
	gen   uint64
}

func runtimeConnClosed(h *runtimeConn) bool {
	if h == nil || h.peer == nil {
		return false
	}
	select {
	case <-h.peer.Done():
		return true
	default:
		return false
	}
}

func (b *runtimeRegistry) hasUnlistedAgyRuntime(rt string) bool {
	if b == nil || rt == "" {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.conns {
		if runtimeConnClosed(h) {
			continue
		}
		h.mu.Lock()
		agent := h.hello.Agent
		if agent == "" {
			agent = h.hello.Runtime
		}
		pending := h.ready && agent == agyAgent && h.hello.Runtime == rt && !h.sessionsListed
		h.mu.Unlock()
		if pending {
			return true
		}
	}
	return false
}

type agyRuntimeSnapshot struct {
	host *runtimeConn
	row  proto.Session
}

func (n *Node) setAgyIdleCompaction(p assistantwire.AgyIdleCompaction) {
	n.agyIdlePolicy.Set(n.dir, p)
}

func (n *Node) agyIdleCompactionPolicy() assistantwire.AgyIdleCompaction {
	return n.agyIdlePolicy.Current(n.dir)
}

// agyIdleAssistant recognizes assistant conversations that run in project directories, including scheduled ones
// started before the node saved the runtime's assistant role.
func (n *Node) agyIdleAssistant(id string) bool {
	if n.state != nil {
		if st, ok := n.state.get(id); ok && (st.RuntimeAssistant || st.TaskExecution || st.IsMain) {
			return true
		}
	}
	return n.isAssistantSession(id)
}

type agyIdleThresholds struct {
	assistantwire.AgyIdleThresholds
	assistant        bool
	skipIdleBackstop bool
	warmTokens       int
}

func (n *Node) agyIdleLimits(p assistantwire.AgyIdleCompaction, id string, assistant bool) agyIdleThresholds {
	mainOrLead := slices.Contains(p.MainCompactSessions, id)
	assistant = assistant || mainOrLead || n.agyIdleAssistant(id)
	limits := agyIdleThresholds{AgyIdleThresholds: p.For(assistant), assistant: assistant,
		skipIdleBackstop: compactbeforeinput.MainLeadsOnlyIdleBackstop(p.AssistantMainLeadsOnly, assistant, mainOrLead)}
	// Every Assistant conversation compacts between turns at the window (#24940); task Agents keep their thresholds.
	if assistant && p.MainCompactWindow > 0 {
		limits.warmTokens = p.MainCompactWindow
	}
	return limits
}

func (n *Node) setPendingInteractionSessions(ids []string) {
	next := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id != "" {
			next[id] = true
		}
	}
	n.agyIdleMu.Lock()
	n.pendingIxSessions = next
	n.agyIdleMu.Unlock()
}

func (n *Node) hasPendingInteraction(id string) bool {
	if id == "" {
		return false
	}
	n.agyIdleMu.Lock()
	defer n.agyIdleMu.Unlock()
	return n.pendingIxSessions[id]
}

func (n *Node) isKeptSession(id string) bool {
	if id == "" {
		return false
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.kept[id]
}

// isManagedAgySession reports whether id is a Persona-managed Antigravity session (either an assistant/direction
// conversation or a Persona-started task Agent).
func (n *Node) isManagedAgySession(id string) bool {
	if id == "" {
		return false
	}
	if n.isAssistantSession(id) {
		return true
	}
	if n.state != nil {
		if _, ok := n.state.get(id); ok {
			return true
		}
	}
	if n.runtimes != nil && n.runtimes.wasStarted(id) {
		return true
	}
	return n.isKeptSession(id)
}

func (n *Node) agySessionSafeIdle(h *runtimeConn, row proto.Session) bool {
	return n.agySessionSafeIdleCheck(h, row, true)
}

func (n *Node) agySessionSafeIdleCheck(h *runtimeConn, row proto.Session, checkGuestCwd bool) bool {
	if h == nil || h.peer == nil || runtimeConnClosed(h) || h.agent() != agyAgent {
		return false
	}
	if !agy.RowSafeIdle(row) {
		return false
	}
	if n.reload.Preparing() {
		return false
	}
	id := row.SessionID
	if n.runtimes != nil && n.runtimes.ownerOf(id) != h {
		return false
	}
	if !n.isManagedAgySession(id) {
		return false
	}
	if n.runtimes != nil && n.runtimes.compacting(id) {
		return false
	}
	if n.activeAskTable().Active(id) || n.hasPendingInteraction(id) {
		return false
	}
	if n.state != nil {
		if !n.recordsLoaded() {
			return false
		}
		if _, revoked := n.state.revokedGuestKind(id); revoked {
			return false
		}
		if _, ok := n.state.hasGuestRoomID(id); ok {
			return false
		}
		if st, ok := n.state.get(id); ok && (st.SegmentRetired || len(st.Tasks) > 0 || st.IsSubagent || st.Guest != nil || strings.TrimSpace(st.GuestKind) != "" || st.GuestRoomID != "" || st.RevokedGuestRoomID != "") {
			return false
		}
	}
	if checkGuestCwd {
		if isGuest, _, _, _, _ := n.guestSessionInfoFast(id, row.Cwd); isGuest {
			return false
		}
	}
	if _, _, held := n.agyOpenIn(id); held {
		return false
	}
	return !n.agySwarmWorks(id) // its workers post to it
}

func (n *Node) deleteAgyIdleCandidates(drop []agyIdlePruneCandidate) {
	if len(drop) == 0 {
		return
	}
	n.agyIdleMu.Lock()
	for _, c := range drop {
		cur, ok := n.agyIdleSessions[c.id]
		if !ok || cur != c.state {
			continue
		}
		if cur != nil && cur.gen != c.gen {
			continue
		}
		delete(n.agyIdleSessions, c.id)
	}
	n.agyIdleMu.Unlock()
}

func (n *Node) observeAgySessions(h *runtimeConn, list []proto.Session) {
	if h == nil || runtimeConnClosed(h) || h.agent() != agyAgent {
		return
	}
	now := n.agyNow()
	policy := n.agyIdleCompactionPolicy()
	seen := make(map[string]bool, len(list))
	var ended []string
	for _, row := range list {
		if row.SessionID == "" {
			continue
		}
		// Multiple AGY companions can be connected on one node (e.g. CLI + Desktop); only the current
		// owner of a session updates its idle compaction state so a non-owner cannot reset latch/cooldown.
		if n.runtimes != nil && n.runtimes.ownerOf(row.SessionID) != h {
			continue
		}
		seen[row.SessionID] = true
		thresholds := n.agyIdleLimits(policy, row.SessionID, false)
		safe := n.agySessionSafeIdleCheck(h, row, false)
		// Re-check ownership after agySessionSafeIdle (which performs agyOpenIn disk I/O) so an older
		// companion returning late cannot overwrite a newer owner's st.host or reset its latch/cooldown.
		if runtimeConnClosed(h) {
			return
		}
		if n.runtimes != nil && n.runtimes.ownerOf(row.SessionID) != h {
			delete(seen, row.SessionID)
			continue
		}
		// A turn that ended at or above the soft window compacts now, not before the next input (#35565).
		if _, settled := n.updateAgyIdleState(h, row, safe, thresholds, now); settled && thresholds.Enabled && thresholds.assistant &&
			agy.WarmDue(thresholds.warmTokens, int(row.ContextTokens), 0, row.UpdatedAt, now, true) {
			ended = append(ended, row.SessionID)
		}
	}
	n.compactAgyAtTurnEnd(h, ended)
	// Only prune entries that belonged to h (leaving other AGY companions' state intact), and verify
	// outside agyIdleMu that no other companion owns the session and no reconnecting companion for the
	// same runtime id is still awaiting its initial session list.
	var stale []agyIdlePruneCandidate
	n.agyIdleMu.Lock()
	for id, st := range n.agyIdleSessions {
		if seen[id] {
			continue
		}
		if st == nil {
			stale = append(stale, agyIdlePruneCandidate{id: id})
		} else if st.host == nil || st.host == h {
			stale = append(stale, agyIdlePruneCandidate{id: id, host: st.host, state: st, gen: st.gen})
		}
	}
	n.agyIdleMu.Unlock()
	if len(stale) == 0 {
		return
	}
	var drop []agyIdlePruneCandidate
	for _, c := range stale {
		if n.runtimes != nil && n.runtimes.ownerOf(c.id) != nil {
			continue
		}
		if c.host != nil && n.runtimes != nil && n.runtimes.hasUnlistedAgyRuntime(c.host.id()) {
			continue
		}
		drop = append(drop, c)
	}
	n.deleteAgyIdleCandidates(drop)
}

// updateAgyIdleState records one observation of row. settled reports that it began a safe-idle period on a session
// already observed: the end of a turn (or of whatever kept the session busy) that this node saw happen.
func (n *Node) updateAgyIdleState(h *runtimeConn, row proto.Session, safe bool, limits agyIdleThresholds, now time.Time) (idleSince time.Time, settled bool) {
	persistedRowAt, hasPersisted := n.persistedAgyIdleUncompactable(row.SessionID)
	persistedCompactedAt, hasCompacted := n.persistedAgyIdleCompacted(row.SessionID)
	clearPersisted := false
	clearCompacted := false
	func() {
		n.agyIdleMu.Lock()
		defer n.agyIdleMu.Unlock()
		if n.agyIdleSessions == nil {
			n.agyIdleSessions = map[string]*agyIdleState{}
		}
		st := n.agyIdleSessions[row.SessionID]
		known := st != nil
		if st == nil {
			st = &agyIdleState{}
			n.agyIdleSessions[row.SessionID] = st
		}
		if hasPersisted && !st.uncompactable {
			st.uncompactable = true
			st.uncompactableRowAt = persistedRowAt
		}
		if hasCompacted && !st.attempted && st.lastAttempt.IsZero() {
			st.attempted = true
			st.compactedRowAt = persistedCompactedAt
		}
		if h != nil {
			st.host = h
		}
		tokenThreshold := limits.ContextTokens
		if limits.warmTokens > 0 {
			if st.warmAttempt {
				tokenThreshold = limits.warmTokens
			} else if (hasPersisted || hasCompacted) && st.lastAttempt.IsZero() {
				// A session restored after a restart could have been compacted under either trigger.
				tokenThreshold = min(tokenThreshold, limits.warmTokens)
			}
		}
		if int(row.ContextTokens) < tokenThreshold {
			st.attempted = false
			st.compactedRowAt = time.Time{}
			st.lastAttempt = time.Time{}
			st.attemptToken = 0
			st.warmAttempt = false
			st.failures = 0
			if st.uncompactable || hasPersisted {
				st.uncompactable = false
				st.uncompactableRowAt = time.Time{}
				clearPersisted = true
			}
			if hasCompacted {
				clearCompacted = true
			}
		} else if st.uncompactable && !row.UpdatedAt.IsZero() && row.UpdatedAt.After(st.uncompactableRowAt) {
			st.uncompactable = false
			st.uncompactableRowAt = time.Time{}
			st.attempted = false
			st.compactedRowAt = time.Time{}
			st.lastAttempt = time.Time{}
			st.failures = 0
			st.warmAttempt = false
			clearPersisted = true
			if hasCompacted {
				clearCompacted = true
			}
		} else if st.attempted && !st.compactedRowAt.IsZero() && st.attemptToken == 0 &&
			(row.Status == proto.StatusWorking || row.Status == proto.StatusBlocked || (!row.UpdatedAt.IsZero() && row.UpdatedAt.After(st.compactedRowAt.Add(5*time.Second)))) {
			// Real activity (a new working/blocked turn or a timestamp past post-compact settlement) clears the compaction watermark.
			st.attempted = false
			st.compactedRowAt = time.Time{}
			st.lastAttempt = time.Time{}
			st.failures = 0
			st.warmAttempt = false
			clearCompacted = true
		} else if !st.attempted && st.failures > 0 && row.UpdatedAt.After(st.lastRowTime) && row.UpdatedAt.After(st.lastAttempt) {
			st.lastAttempt = time.Time{}
			st.failures = 0
			st.warmAttempt = false
		}
		if !safe {
			st.safeIdleSince = time.Time{}
			st.warmIdleSince = time.Time{}
			st.lastRowTime = row.UpdatedAt
			st.lastTokens = int(row.ContextTokens)
			st.gen++
			return
		}
		// Note when we actually observe safe idle begin. The row timestamp alone may predate a guard clearing (for
		// example a pending interaction), and newer activity begins it again.
		if st.warmIdleSince.IsZero() || st.warmIdleSince.After(now) || row.UpdatedAt.After(st.lastRowTime) {
			st.warmIdleSince = now
			settled = known
		}
		if st.safeIdleSince.IsZero() {
			if !row.UpdatedAt.IsZero() && !row.UpdatedAt.After(now) {
				st.safeIdleSince = row.UpdatedAt
			} else {
				st.safeIdleSince = now
			}
		} else if st.safeIdleSince.After(now) {
			// On a wall-clock rollback, reset safeIdleSince to now rather than an older row.UpdatedAt so
			// rollback cannot immediately trip IdleMinutes and trigger a false compaction.
			st.safeIdleSince = now
		} else if !row.UpdatedAt.IsZero() && row.UpdatedAt.After(st.lastRowTime) && row.UpdatedAt.After(st.safeIdleSince) {
			if row.UpdatedAt.After(now) {
				st.safeIdleSince = now
			} else {
				st.safeIdleSince = row.UpdatedAt
			}
		}
		st.lastRowTime = row.UpdatedAt
		st.lastTokens = int(row.ContextTokens)
		st.gen++
		idleSince = st.safeIdleSince
	}()
	if clearPersisted {
		n.clearPersistedAgyIdleUncompactable(row.SessionID)
	}
	if clearCompacted {
		n.clearPersistedAgyIdleCompacted(row.SessionID)
	}
	return idleSince, settled
}

func agyIdleQuotaScope(h *runtimeConn, row proto.Session) string {
	launcher := cmp.Or(row.Launcher, h.helloLauncher(), agyAgent)
	return proto.AgyAccountScope(launcher, runtimeQuotaScope(h.id(), launcher))
}

type agyIdleMatch struct {
	scope     string
	idleFor   time.Duration
	threshold int
	warm      bool
}

// agyIdleReady returns a zero threshold when no automatic compaction may start.
func (n *Node) agyIdleReady(h *runtimeConn, row proto.Session, policy agyIdleThresholds, now time.Time, proactive bool) agyIdleMatch {
	tokens := int(row.ContextTokens)
	age := now.Sub(row.UpdatedAt)
	// A proactive check runs at a turn's end or on the reaper's sweep; one before an input only near the hard limit.
	warm := policy.assistant && agy.WarmDue(policy.warmTokens, tokens, n.agyHardLimit(row), row.UpdatedAt, now, proactive)
	if !policy.Enabled || (!warm && tokens < policy.ContextTokens) {
		return agyIdleMatch{}
	}
	// Main/leads-only: proactive long-idle backstop skips one-off Assistant chats; warm and pre-input stay.
	if policy.skipIdleBackstop && proactive && !warm {
		return agyIdleMatch{}
	}
	maxAge := compactbeforeinput.AgyMaxIdleAge(policy.IdleMinutes)
	// Skip dormant sessions (or rows with unknown last activity) before running disk I/O in
	// agySessionSafeIdle on every periodic sweep. Pre-input compaction (proactive == false)
	// still runs when the session is explicitly woken by a new message.
	if proactive && !warm && (row.UpdatedAt.IsZero() || age > maxAge) {
		return agyIdleMatch{}
	}
	if h == nil || h.peer == nil || runtimeConnClosed(h) || h.agent() != agyAgent {
		return agyIdleMatch{}
	}
	if n.runtimes != nil && n.runtimes.ownerOf(row.SessionID) != h {
		return agyIdleMatch{}
	}
	scope := agyIdleQuotaScope(h, row)
	ready, retry := n.agyQuota.Ready(scope, row, now)
	if !ready {
		return agyIdleMatch{}
	}
	safe := n.agySessionSafeIdle(h, row)
	if runtimeConnClosed(h) || (n.runtimes != nil && n.runtimes.ownerOf(row.SessionID) != h) {
		return agyIdleMatch{}
	}
	idleSince, _ := n.updateAgyIdleState(h, row, safe, policy, now)
	if !safe || idleSince.IsZero() {
		return agyIdleMatch{}
	}
	match := agyIdleMatch{idleFor: now.Sub(idleSince)}
	minIdle := time.Duration(policy.IdleMinutes) * time.Minute
	idleEligible := tokens >= policy.ContextTokens && (match.idleFor >= minIdle || retry)
	if idleEligible && proactive && (row.UpdatedAt.IsZero() || age < 0 || age > maxAge || match.idleFor > maxAge) {
		idleEligible = false
	}
	switch {
	case idleEligible:
		match.threshold = policy.ContextTokens
	case warm:
		match.threshold, match.warm = policy.warmTokens, true
	default:
		return match
	}
	n.agyIdleMu.Lock()
	st := n.agyIdleSessions[row.SessionID]
	latched := st != nil && st.attempted
	uncompactable := st != nil && st.uncompactable
	cooling := st != nil && !st.lastAttempt.IsZero() && now.Sub(st.lastAttempt) < agy.RetryDelay(st.failures)
	n.agyIdleMu.Unlock()
	if latched || uncompactable || cooling {
		return agyIdleMatch{idleFor: match.idleFor}
	}
	match.scope = scope
	return match
}

func (n *Node) beginAgyIdleAttempt(h *runtimeConn, id string, now time.Time, match agyIdleMatch) (agyIdleAttempt, bool) {
	permit, ok := n.agyQuota.Reserve(match.scope, now)
	if !ok {
		return agyIdleAttempt{}, false
	}
	// A reservation can cross a manager round trip. Recheck the owner before
	// marking the session or dispatching work to a superseded companion.
	if runtimeConnClosed(h) || (n.runtimes != nil && n.runtimes.ownerOf(id) != h) {
		n.agyQuota.Finish(permit, id, n.agyNow(), false, false)
		return agyIdleAttempt{}, false
	}
	attempt := n.markAgyIdleAttempt(h, id, now, match.warm)
	attempt.quota = permit
	return attempt, true
}

func (n *Node) markAgyIdleAttempt(h *runtimeConn, id string, now time.Time, warm bool) agyIdleAttempt {
	n.agyIdleMu.Lock()
	defer n.agyIdleMu.Unlock()
	if n.agyIdleSessions == nil {
		n.agyIdleSessions = map[string]*agyIdleState{}
	}
	st := n.agyIdleSessions[id]
	if st == nil {
		st = &agyIdleState{}
		n.agyIdleSessions[id] = st
	}
	n.agyAttemptSeq++
	attempt := agyIdleAttempt{
		token: n.agyAttemptSeq, previousAttempted: st.attempted,
		previousAt: st.lastAttempt, previousWarm: st.warmAttempt,
	}
	if h != nil {
		st.host = h
	}
	st.attemptToken = attempt.token
	st.warmAttempt = warm
	st.attempted = true
	st.lastAttempt = now
	st.gen++
	return attempt
}

func (n *Node) recordAgyIdleSuccess(h *runtimeConn, id string, attempt agyIdleAttempt, rowUpdatedAt time.Time) {
	staleOwner := runtimeConnClosed(h) || (n.runtimes != nil && n.runtimes.ownerOf(id) != h)
	n.agyQuota.Finish(attempt.quota, id, n.agyNow(), !staleOwner, false)
	watermark := rowUpdatedAt
	if !staleOwner && h != nil {
		if cur, ok := h.row(id); ok && cur.UpdatedAt.After(watermark) {
			watermark = cur.UpdatedAt
		}
	}
	persist := false
	n.agyIdleMu.Lock()
	if st := n.agyIdleSessions[id]; st != nil && attempt.token != 0 && st.attemptToken == attempt.token {
		st.attemptToken = 0
		if staleOwner {
			st.attempted = attempt.previousAttempted
			st.lastAttempt = attempt.previousAt
			st.warmAttempt = attempt.previousWarm
		} else {
			if st.lastRowTime.After(watermark) {
				watermark = st.lastRowTime
			}
			st.compactedRowAt = watermark
			persist = true
		}
		st.gen++
	}
	n.agyIdleMu.Unlock()
	if persist {
		n.persistAgyIdleCompacted(id, watermark)
	}
}

// A rejected send and a later settlement must drive the same retry policy.
func (n *Node) completeAgyIdleAttempt(h *runtimeConn, id string, rowUpdatedAt time.Time, attempt agyIdleAttempt, err error, trigger string) {
	if err == nil {
		n.recordAgyIdleSuccess(h, id, attempt, rowUpdatedAt)
		return
	}
	permanent := agy.UnreadableError(err)
	n.recordAgyIdleFailureWithCause(h, id, n.agyNow(), attempt, permanent, agy.QuotaFailure(err), rowUpdatedAt)
	if permanent {
		n.logger.Printf("agy %s: %s auto-compact skipped until activity (unreadable session): %v", id, trigger, err)
	} else {
		n.logger.Printf("agy %s: %s auto-compact failed: %v", id, trigger, err)
	}
}

func (n *Node) recordAgyIdleFailure(h *runtimeConn, id string, now time.Time, attempt agyIdleAttempt) {
	n.recordAgyIdleFailureWithCause(h, id, now, attempt, false, false, time.Time{})
}

func (n *Node) recordAgyIdleFailureWithCause(h *runtimeConn, id string, now time.Time, attempt agyIdleAttempt, permanent, quota bool, rowUpdatedAt time.Time) {
	staleOwner := runtimeConnClosed(h) || (n.runtimes != nil && n.runtimes.ownerOf(id) != h)
	n.agyQuota.Finish(attempt.quota, id, now, false, quota && !staleOwner)
	persist := false
	n.agyIdleMu.Lock()
	st := n.agyIdleSessions[id]
	if st == nil || attempt.token == 0 || st.attemptToken != attempt.token {
		n.agyIdleMu.Unlock()
		return
	}
	st.attemptToken = 0
	if staleOwner {
		st.attempted = attempt.previousAttempted
		st.lastAttempt = attempt.previousAt
		st.warmAttempt = attempt.previousWarm
	} else if permanent && (st.lastRowTime.IsZero() || !st.lastRowTime.After(rowUpdatedAt)) {
		st.attempted = false
		st.lastAttempt = now
		st.failures = 0
		st.uncompactable = true
		st.uncompactableRowAt = rowUpdatedAt
		persist = true
	} else if quota || attempt.quota.IsProbe() {
		// The account cooldown owns this retry. The ordinary session delay
		// could otherwise grow past the two-hour quota ceiling.
		st.attempted = false
		st.lastAttempt = time.Time{}
		st.failures = 0
	} else {
		st.attempted = false
		st.lastAttempt = now
		st.failures++
	}
	st.gen++
	n.agyIdleMu.Unlock()
	if persist {
		n.persistAgyIdleUncompactable(id, rowUpdatedAt)
	}
}

func (n *Node) pruneStaleAgyIdleStates(snaps []agyRuntimeSnapshot) {
	live := make(map[string]bool, len(snaps))
	for _, snap := range snaps {
		live[snap.row.SessionID] = true
	}
	type hostAdopt struct {
		id      string
		newHost *runtimeConn
		state   *agyIdleState
		gen     uint64
	}
	var adopt []hostAdopt
	var check []agyIdlePruneCandidate
	n.agyIdleMu.Lock()
	for _, snap := range snaps {
		if snap.host == nil {
			continue
		}
		if st := n.agyIdleSessions[snap.row.SessionID]; st != nil && st.host != snap.host {
			adopt = append(adopt, hostAdopt{id: snap.row.SessionID, newHost: snap.host, state: st, gen: st.gen})
		}
	}
	for id, st := range n.agyIdleSessions {
		if live[id] {
			continue
		}
		if st == nil {
			check = append(check, agyIdlePruneCandidate{id: id})
		} else {
			check = append(check, agyIdlePruneCandidate{id: id, host: st.host, state: st, gen: st.gen})
		}
	}
	n.agyIdleMu.Unlock()

	if len(adopt) > 0 {
		var verified []hostAdopt
		for _, a := range adopt {
			if !runtimeConnClosed(a.newHost) && (n.runtimes == nil || n.runtimes.ownerOf(a.id) == a.newHost) {
				verified = append(verified, a)
			}
		}
		if len(verified) > 0 {
			n.agyIdleMu.Lock()
			for _, a := range verified {
				if cur, ok := n.agyIdleSessions[a.id]; ok && cur == a.state && cur.gen == a.gen {
					cur.host = a.newHost
					cur.gen++
				}
			}
			n.agyIdleMu.Unlock()
		}
	}

	if len(check) == 0 {
		return
	}
	var drop []agyIdlePruneCandidate
	for _, c := range check {
		if n.runtimes != nil && n.runtimes.ownerOf(c.id) != nil {
			continue
		}
		if c.host != nil {
			if !runtimeConnClosed(c.host) {
				if _, ok := c.host.row(c.id); ok {
					continue
				}
			}
			if n.runtimes != nil && n.runtimes.hasUnlistedAgyRuntime(c.host.id()) {
				continue
			}
		}
		drop = append(drop, c)
	}
	n.deleteAgyIdleCandidates(drop)
}

// sweepAgyIdleCompactions proactively compacts Persona-managed Antigravity sessions whose context and safe-idle
// duration have both crossed their thresholds.
func (n *Node) sweepAgyIdleCompactions(ctx context.Context, now time.Time) {
	if n.runtimes == nil || n.reload.Preparing() {
		return
	}
	n.agyQuota.Flush()
	snaps := n.runtimes.agySnapshots()
	n.pruneStaleAgyIdleStates(snaps)
	policy := n.agyIdleCompactionPolicy()
	if !policy.Enabled {
		return
	}
	for _, snap := range snaps {
		limits := n.agyIdleLimits(policy, snap.row.SessionID, false)
		if match := n.agyIdleReady(snap.host, snap.row, limits, now, true); match.threshold == 0 {
			continue
		}
		if !n.tryAcquireAgyIdleSlot() {
			break
		}
		go n.runAgyIdleCompaction(ctx, snap.host, snap.row.SessionID, n.execution().Writes().TryTake)
	}
}

// runAgyIdleCompaction runs with an idle slot, which it hands to the compaction, under the session's write lock as
// take gives it: the sweep's TryTake, or the turn end's TakeIdle.
func (n *Node) runAgyIdleCompaction(ctx context.Context, h *runtimeConn, id string, take func(string) (func(), bool)) {
	handOffSlot := false
	defer func() {
		if !handOffSlot {
			n.releaseAgyIdleSlot()
		}
	}()
	unlock, ok := take(id)
	if !ok {
		return
	}
	defer unlock()
	if ctx.Err() != nil {
		return
	}
	if runtimeConnClosed(h) || (n.runtimes != nil && n.runtimes.ownerOf(id) != h) {
		return
	}
	row, ok := h.row(id)
	if !ok {
		return
	}
	now := n.agyNow()
	limits := n.agyIdleLimits(n.agyIdleCompactionPolicy(), id, false)
	match := n.agyIdleReady(h, row, limits, now, true)
	if match.threshold == 0 {
		return
	}
	attempt, ok := n.beginAgyIdleAttempt(h, id, now, match)
	if !ok {
		return
	}
	rowUpdatedAt := row.UpdatedAt
	compaction, err := n.startRuntimeCompactionLocked(ctx, h, id, limits.assistant, true, false)
	if err != nil {
		n.completeAgyIdleAttempt(h, id, rowUpdatedAt, attempt, err, "idle")
		return
	}
	n.logger.Printf("agy %s: idle %s with %d tokens (>= %d), auto-compacting", id, match.idleFor.Round(time.Second), row.ContextTokens, match.threshold)
	handOffSlot = true
	go func() {
		defer n.releaseAgyIdleSlot()
		<-compaction.done
		n.completeAgyIdleAttempt(h, id, rowUpdatedAt, attempt, compaction.result(), "idle")
	}()
}

// compactAgyAtTurnEnd starts the silent compaction of the Assistant conversations whose turn just ended at or above
// their soft window, in the pause after it rather than in front of the next input. An input on its way goes first,
// and the end of its own turn tries again; a session list being built holds the write lock only for a moment, so that
// is waited for (TakeIdle). runAgyIdleCompaction checks the session again under the lock. The start is bounded by its
// own call timeout, as the companion's runtime.sessions that report the end carry no context of their own.
func (n *Node) compactAgyAtTurnEnd(h *runtimeConn, ids []string) {
	for _, id := range ids {
		if !n.tryAcquireAgyIdleSlot() {
			return // the reaper's sweep tries again while the turn is recent
		}
		go n.runAgyIdleCompaction(context.Background(), h, id, n.execution().TakeIdle)
	}
}

// agyHardLimit is the model window an Antigravity row's context runs into: the one agy reports with its usage, else
// what the launcher, the model catalog or the known model rules give (agyContextWindowFor); 0 when none is known.
func (n *Node) agyHardLimit(row proto.Session) int {
	return n.agyContextWindowFor(&row, row.Model, int(row.ContextWindow), int(row.ContextTokens))
}

// awaitAgySilentCompaction waits for the checkpoint or end of an automatic silent compaction in flight, for example one
// the idle sweep started right before this input. A warm one, started at a turn's end, does not hold the input unless
// the context is close to the hard limit: the input goes on to the runtime, which queues it behind the compaction
// prompt and runs it as a turn of its own once that prompt ends, or steers it in once the prompt goes on working past
// its checkpoint (docs/integrations/runtimes.md). The node sends it no steer while the compaction runs (steerBlocked).
func (n *Node) awaitAgySilentCompaction(ctx context.Context, h *runtimeConn, id string) error {
	active := n.runtimes.activeCompaction(id)
	if active == nil || !active.silent {
		return nil
	}
	n.agyIdleMu.Lock()
	st := n.agyIdleSessions[id]
	warm := st != nil && st.attemptToken != 0 && st.warmAttempt
	n.agyIdleMu.Unlock()
	if row, _ := h.row(id); warm && !agy.PreInputDue(int(row.ContextTokens), n.agyHardLimit(row)) {
		return nil
	}
	select {
	case <-active.checkpoint:
	case <-active.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

// agyIdleCompactBeforeInput ensures a safe-idle Antigravity session over its idle thresholds—or an Assistant
// conversation at its warm compaction window and close to its model's hard limit—is compacted before delivering new
// input. If a silent compaction is in flight, a checkpoint lets the runtime queue or steer input while the prompt
// finishes (awaitAgySilentCompaction). Failures are logged and never block delivering the caller's message.
func (n *Node) agyIdleCompactBeforeInput(ctx context.Context, h *runtimeConn, id, text string, images []proto.Image, isAssistant, lockHeld bool) error {
	if h == nil || h.agent() != agyAgent || id == "" {
		return nil
	}
	if strings.TrimSpace(text) == "" && len(images) == 0 {
		return nil
	}
	if agy.SkipPreInputCommand(text, len(images)) {
		return nil
	}
	// A silent compaction already running is waited for before taking the input lock or delivering the message.
	if err := n.awaitAgySilentCompaction(ctx, h, id); err != nil {
		return err
	}
	if n.state != nil {
		if rk, revoked := n.state.revokedGuestKind(id); revoked {
			if rk == guestMeeting {
				return errRoomRecord
			}
			return errGuestAgent
		}
	}
	if !lockHeld {
		unlock := n.execution().Writes().Take(id)
		defer unlock()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := n.awaitAgySilentCompaction(ctx, h, id); err != nil {
			return err
		}
		if n.state != nil {
			if rk, revoked := n.state.revokedGuestKind(id); revoked {
				if rk == guestMeeting {
					return errRoomRecord
				}
				return errGuestAgent
			}
		}
	}
	if isGuest, _, _, _, _ := n.guestSessionInfoFast(id, ""); isGuest {
		return nil
	}
	if runtimeConnClosed(h) || (n.runtimes != nil && n.runtimes.ownerOf(id) != h) {
		return nil
	}
	row, ok := h.row(id)
	if !ok {
		return nil
	}
	now := n.agyNow()
	limits := n.agyIdleLimits(n.agyIdleCompactionPolicy(), id, isAssistant)
	// The end of each turn compacts an Assistant conversation at warmTokens (observeAgySessions), so back-to-back
	// turns cannot starve it; before an input only one close to its model's hard limit compacts first (#35565).
	match := n.agyIdleReady(h, row, limits, now, false)
	if match.threshold == 0 {
		return nil
	}
	if runtimeConnClosed(h) || (n.runtimes != nil && n.runtimes.ownerOf(id) != h) {
		return nil
	}
	if !n.tryAcquireAgyIdleSlot() {
		return nil
	}
	handOffSlot := false
	defer func() {
		if !handOffSlot {
			n.releaseAgyIdleSlot()
		}
	}()
	attempt, ok := n.beginAgyIdleAttempt(h, id, now, match)
	if !ok {
		return nil
	}
	rowUpdatedAt := row.UpdatedAt
	compaction, err := n.startRuntimeCompactionLocked(ctx, h, id, limits.assistant, true, false)
	if err != nil {
		n.completeAgyIdleAttempt(h, id, rowUpdatedAt, attempt, err, "pre-input")
		if n.state != nil {
			if _, revoked := n.state.revokedGuestKind(id); revoked {
				return err
			}
		}
		return nil
	}
	if match.warm {
		n.logger.Printf("agy %s: pre-input warm auto-compact near the context limit with %d of %d tokens (>= %d)", id, row.ContextTokens, n.agyHardLimit(row), match.threshold)
	} else {
		n.logger.Printf("agy %s: pre-input auto-compact after %s idle with %d tokens (>= %d)", id, match.idleFor.Round(time.Second), row.ContextTokens, match.threshold)
	}
	complete := func() {
		n.completeAgyIdleAttempt(h, id, rowUpdatedAt, attempt, compaction.result(), "pre-input")
	}
	select {
	case <-compaction.done:
		complete()
		return nil
	case <-compaction.checkpoint:
	case <-ctx.Done():
	}
	// The prompt still owns the slot until its final result, even when input can proceed.
	handOffSlot = true
	go func() {
		defer n.releaseAgyIdleSlot()
		<-compaction.done
		complete()
	}()
	return ctx.Err()
}
