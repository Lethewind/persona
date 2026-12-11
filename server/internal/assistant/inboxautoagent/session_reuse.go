package inboxautoagent

import (
	"cmp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// MaxSameChatSessionReuses bounds how many consecutive follow-up events may reuse a single AI twin
	// session in the same chat before rotating cleanly to a fresh session.
	MaxSameChatSessionReuses = 5

	// MaxRecentChatMatters caps how many recently closed same-chat matters are injected as continuity context.
	MaxRecentChatMatters = 3

	reuseTrackerMaxEntries = 512
)

// EffectiveSessionReuseWindow returns the configured short window for same-chat AI twin context and session reuse.
// Zero disables reuse.
func EffectiveSessionReuseWindow(cfg assistantwire.InboxAgentConfig) time.Duration {
	mins := cfg.EffectiveSessionReuseWindowMinutes()
	if mins <= 0 {
		return 0
	}
	return time.Duration(mins) * time.Minute
}

// ReusableChatSession identifies a recently closed same-chat item whose idle AI twin session is eligible
// for exclusive ownership transfer to a new follow-up event. All fields are unexported to satisfy domain rules.
type ReusableChatSession struct {
	sourceItemID string
	sourceTitle  string
	machineID    string
	sessionID    string
	doneAt       time.Time
}

func (r ReusableChatSession) SourceItemID() string { return r.sourceItemID }
func (r ReusableChatSession) SourceTitle() string  { return r.sourceTitle }
func (r ReusableChatSession) MachineID() string    { return r.machineID }
func (r ReusableChatSession) SessionID() string    { return r.sessionID }
func (r ReusableChatSession) DoneAt() time.Time    { return r.doneAt }

// ChatSessionReuseTracker coordinates in-flight reservations and reuse counts for same-chat AI twin sessions.
// All fields are unexported to satisfy library domain rules.
type ChatSessionReuseTracker struct {
	mu       sync.Mutex
	counts   map[string]int
	lastAt   map[string]time.Time
	reserved map[string]string
}

func reuseSessionKey(machineID, sessionID string) string {
	return machineID + "\x00" + sessionID
}

// TryReserve claims exclusive in-flight adoption of (machineID, sessionID) for adopterItemID.
func (t *ChatSessionReuseTracker) TryReserve(machineID, sessionID, adopterItemID string) bool {
	if t == nil || sessionID == "" || adopterItemID == "" {
		return false
	}
	k := reuseSessionKey(machineID, sessionID)
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.reserved == nil {
		t.reserved = make(map[string]string)
	}
	if cur, ok := t.reserved[k]; ok && cur != adopterItemID {
		return false
	}
	t.reserved[k] = adopterItemID
	return true
}

// ReleaseReserve releases an adoption reservation held by adopterItemID.
func (t *ChatSessionReuseTracker) ReleaseReserve(machineID, sessionID, adopterItemID string) {
	if t == nil || sessionID == "" {
		return
	}
	k := reuseSessionKey(machineID, sessionID)
	t.mu.Lock()
	if t.reserved[k] == adopterItemID {
		delete(t.reserved, k)
	}
	t.mu.Unlock()
}

// IsReserved reports whether another item currently holds an in-flight adoption reservation on (machineID, sessionID).
func (t *ChatSessionReuseTracker) IsReserved(machineID, sessionID string) bool {
	if t == nil || sessionID == "" {
		return false
	}
	t.mu.Lock()
	_, ok := t.reserved[reuseSessionKey(machineID, sessionID)]
	t.mu.Unlock()
	return ok
}

// Count returns how many times (machineID, sessionID) has already been reused across closed items.
func (t *ChatSessionReuseTracker) Count(machineID, sessionID string) int {
	if t == nil || sessionID == "" {
		return 0
	}
	t.mu.Lock()
	n := t.counts[reuseSessionKey(machineID, sessionID)]
	t.mu.Unlock()
	return n
}

// Record increments the reuse count for (machineID, sessionID) and prunes old entries when bounded capacity is exceeded.
func (t *ChatSessionReuseTracker) Record(machineID, sessionID string, now time.Time) int {
	if t == nil || sessionID == "" {
		return 0
	}
	k := reuseSessionKey(machineID, sessionID)
	nowUTC := now.UTC()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.counts == nil {
		t.counts = make(map[string]int)
	}
	if t.lastAt == nil {
		t.lastAt = make(map[string]time.Time)
	}
	t.counts[k]++
	t.lastAt[k] = nowUTC
	if len(t.counts) > reuseTrackerMaxEntries {
		cutoff := nowUTC.Add(-2 * time.Hour)
		for key, at := range t.lastAt {
			if at.Before(cutoff) {
				delete(t.counts, key)
				delete(t.lastAt, key)
			}
		}
	}
	return t.counts[k]
}

// SelectRecentChatMatters collects up to limit recently closed items from the same chat within window,
// sorted newest-first and sanitized for prompt injection. Callers must exclude visibility-blocked items via inspect.
func SelectRecentChatMatters[K comparable, I any](
	items map[K]I,
	targetID, targetChatKey string,
	now time.Time,
	window time.Duration,
	limit int,
	loc *time.Location,
	inspect func(I) (id, chatKey, title, summary, recap, doneBy string, doneAt time.Time, eligible bool),
) []prompts.InboxRecentChatMatter {
	if targetChatKey == "" || window <= 0 || limit <= 0 || len(items) == 0 {
		return nil
	}
	if loc == nil {
		loc = time.UTC
	}
	nowUTC := now.UTC()
	type candidate struct {
		id      string
		title   string
		summary string
		recap   string
		doneBy  string
		doneAt  time.Time
	}
	var cands []candidate
	for _, it := range items {
		id, chatKey, title, summary, recap, doneBy, doneAt, eligible := inspect(it)
		if !eligible || id == "" || id == targetID || chatKey != targetChatKey || doneAt.IsZero() {
			continue
		}
		doneUTC := doneAt.UTC()
		if nowUTC.Before(doneUTC) || nowUTC.Sub(doneUTC) > window {
			continue
		}
		cleanTitle := clipLine(inboxcontext.StripInternalIDs(title), 60)
		cleanSummary := clipLine(inboxcontext.StripInternalIDs(summary), 120)
		cleanRecap := clipLine(inboxcontext.StripInternalIDs(recap), 220)
		if cleanTitle == "" && cleanSummary == "" && cleanRecap == "" {
			continue
		}
		cands = append(cands, candidate{
			id:      id,
			title:   cleanTitle,
			summary: cleanSummary,
			recap:   cleanRecap,
			doneBy:  strings.TrimSpace(doneBy),
			doneAt:  doneUTC,
		})
	}
	if len(cands) == 0 {
		return nil
	}
	slices.SortFunc(cands, func(a, b candidate) int {
		if d := b.doneAt.Compare(a.doneAt); d != 0 {
			return d
		}
		return cmp.Compare(a.id, b.id)
	})
	if len(cands) > limit {
		cands = cands[:limit]
	}
	out := make([]prompts.InboxRecentChatMatter, 0, len(cands))
	for _, c := range cands {
		out = append(out, prompts.InboxRecentChatMatter{
			Title:   c.title,
			Summary: c.summary,
			Recap:   c.recap,
			Outcome: c.doneBy,
			Closed:  c.doneAt.In(loc).Format("15:04"),
		})
	}
	return out
}

// SelectReusableChatSession picks the newest recently closed same-chat item within window whose idle AI twin
// session is not owned by any open item, not reserved, not braking, not lost, matches targetMachine, and is
// below maxReuses. Callers must enforce visibility/policy eligibility via inspect.
func SelectReusableChatSession[K comparable, I any](
	items map[K]I,
	targetID, targetChatKey, targetMachine string,
	now time.Time,
	window time.Duration,
	maxReuses int,
	sameMachine func(a, b string) bool,
	lost func(sessionID string) bool,
	tracker *ChatSessionReuseTracker,
	brakes *HardBrakeQueue,
	inspect func(I) (id, chatKey, title, machineID, sessionID string, doneAt time.Time, open, eligible bool),
) (ReusableChatSession, bool) {
	if targetChatKey == "" || window <= 0 || maxReuses <= 0 || len(items) == 0 {
		return ReusableChatSession{}, false
	}
	openSessions := make(map[string]bool)
	for _, it := range items {
		_, _, _, _, sid, _, open, _ := inspect(it)
		if open && sid != "" {
			openSessions[sid] = true
		}
	}
	nowUTC := now.UTC()
	var best ReusableChatSession
	found := false
	for _, it := range items {
		id, chatKey, title, machineID, sid, doneAt, open, eligible := inspect(it)
		if open || !eligible || id == "" || id == targetID || chatKey != targetChatKey || sid == "" || doneAt.IsZero() {
			continue
		}
		doneUTC := doneAt.UTC()
		if nowUTC.Before(doneUTC) || nowUTC.Sub(doneUTC) > window {
			continue
		}
		if openSessions[sid] {
			continue
		}
		if targetMachine != "" && machineID != "" {
			if sameMachine != nil {
				if !sameMachine(machineID, targetMachine) {
					continue
				}
			} else if machineID != targetMachine {
				continue
			}
		}
		if lost != nil && lost(sid) {
			continue
		}
		if tracker != nil && (tracker.IsReserved(machineID, sid) || tracker.Count(machineID, sid) >= maxReuses) {
			continue
		}
		if brakes != nil && brakes.IsSessionBraking(machineID, sid) {
			continue
		}
		if !found || doneUTC.After(best.doneAt) || (doneUTC.Equal(best.doneAt) && id < best.sourceItemID) {
			best = ReusableChatSession{
				sourceItemID: id,
				sourceTitle:  clipLine(inboxcontext.StripInternalIDs(title), 60),
				machineID:    machineID,
				sessionID:    sid,
				doneAt:       doneUTC,
			}
			found = true
		}
	}
	return best, found
}

// IsHealthyReusableTwinSession verifies that a live session snapshot is a healthy, idle Inbox AI twin session
// safe to receive a new event-switch turn. Note that Inbox twin sessions created with OriginInbox have
// sess.Assistant == true, so Assistant is not rejected here.
func IsHealthyReusableTwinSession(
	sess proto.Session,
	found, reachable bool,
	unsendable bool,
	originInbox, mainSessionID, bgSupervisorID string,
	hubQueued int,
	originKnown, originIsInbox bool,
) bool {
	if !reachable || !found || unsendable {
		return false
	}
	if sess.SessionID == "" || sess.IsDeleted() || sess.Starting {
		return false
	}
	if sess.PendingInteractions > 0 || len(sess.Queued) > 0 || hubQueued > 0 {
		return false
	}
	if sess.Status != proto.StatusIdle && sess.Status != proto.StatusDone {
		return false
	}
	if sess.Origin != "" && originInbox != "" && sess.Origin != originInbox {
		return false
	}
	if originKnown && !originIsInbox {
		return false
	}
	if (mainSessionID != "" && sess.SessionID == mainSessionID) || (bgSupervisorID != "" && sess.SessionID == bgSupervisorID) {
		return false
	}
	return true
}

// SelectItemByAgentSession deterministically resolves the Inbox item owning sessionID, preferring an open item
// over closed history and breaking ties by newest UpdatedAt then ID.
func SelectItemByAgentSession[K comparable, I any](
	items map[K]I,
	sessionID string,
	inspect func(I) (id, agentSessionID string, open bool, updatedAt time.Time),
) (I, bool) {
	var bestOpen, bestClosed I
	var bestOpenID, bestClosedID string
	var bestOpenAt, bestClosedAt time.Time
	hasOpen, hasClosed := false, false
	if sessionID == "" {
		return bestOpen, false
	}
	for _, it := range items {
		id, sid, open, updatedAt := inspect(it)
		if sid != sessionID {
			continue
		}
		if open {
			if !hasOpen || updatedAt.After(bestOpenAt) || (updatedAt.Equal(bestOpenAt) && id < bestOpenID) {
				bestOpen, bestOpenID, bestOpenAt, hasOpen = it, id, updatedAt, true
			}
			continue
		}
		if !hasClosed || updatedAt.After(bestClosedAt) || (updatedAt.Equal(bestClosedAt) && id < bestClosedID) {
			bestClosed, bestClosedID, bestClosedAt, hasClosed = it, id, updatedAt, true
		}
	}
	if hasOpen {
		return bestOpen, true
	}
	return bestClosed, hasClosed
}

// RunChatSessionReuse orchestrates same-chat live AI twin session reuse with strict reservation, health probing,
// fresh policy re-authorization, predecessor delivery-lock serialization, exclusive ownership transfer, and
// clean fallback to a fresh session when sending fails.
func RunChatSessionReuse(
	window time.Duration,
	allowKBContext bool,
	targetItemID string,
	now time.Time,
	tracker *ChatSessionReuseTracker,
	findAndReserve func() (ReusableChatSession, bool),
	probeHealthy func(machineID, sessionID string) bool,
	checkFreshConfig func() (ok, enabled, stillAllowKB bool),
	tryLockPrev func(prevItemID string) (unlock func(), ok bool),
	transferOwnership func(cand ReusableChatSession) (transferred, authChanged bool),
	rebindOrigin func(machineID, sessionID string),
	savePrev func(prevItemID string),
	sendPrompt func(machineID, sessionID, prevTitle string) error,
	rollbackOnSendErr func(machineID, sessionID string) (alreadyProgressed bool),
	updateTitle func(machineID, sessionID string),
) (machineID, sessionID string, reused, authChanged bool) {
	if window <= 0 || !allowKBContext {
		return "", "", false, false
	}
	cand, ok := findAndReserve()
	if !ok {
		return "", "", false, false
	}
	defer tracker.ReleaseReserve(cand.MachineID(), cand.SessionID(), targetItemID)

	if !probeHealthy(cand.MachineID(), cand.SessionID()) {
		return "", "", false, false
	}
	freshOK, enabled, stillAllowKB := checkFreshConfig()
	if !freshOK || !enabled {
		return "", "", false, true
	}
	if !stillAllowKB {
		return "", "", false, false
	}
	unlockPrev, locked := tryLockPrev(cand.SourceItemID())
	if !locked {
		return "", "", false, false
	}
	defer unlockPrev()

	transferred, authErr := transferOwnership(cand)
	if authErr {
		return "", "", false, true
	}
	if !transferred {
		return "", "", false, false
	}
	rebindOrigin(cand.MachineID(), cand.SessionID())
	savePrev(cand.SourceItemID())

	if err := sendPrompt(cand.MachineID(), cand.SessionID(), cand.SourceTitle()); err != nil {
		if rollbackOnSendErr != nil && rollbackOnSendErr(cand.MachineID(), cand.SessionID()) {
			tracker.Record(cand.MachineID(), cand.SessionID(), now)
			updateTitle(cand.MachineID(), cand.SessionID())
			return cand.MachineID(), cand.SessionID(), true, false
		}
		return "", "", false, false
	}
	tracker.Record(cand.MachineID(), cand.SessionID(), now)
	updateTitle(cand.MachineID(), cand.SessionID())
	return cand.MachineID(), cand.SessionID(), true, false
}
