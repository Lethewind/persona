package inboxautoagent

import (
	"cmp"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/breakerreg"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// DefaultHardBrakeSuppressionTTL bounds how long stale tool approval cards are rejected after
	// an Inbox item closes or an auto-started Agent is hard-braked.
	DefaultHardBrakeSuppressionTTL = 5 * time.Minute

	hardBrakeSuppressMaxEntries = 512
)

// HardBrakeTarget captures the post-commit interrupt and auto-agent stop targets for one closed Inbox item.
// All fields are unexported to satisfy library domain rules.
type HardBrakeTarget struct {
	itemID      string
	why         string
	twinMachine string
	twinSession string
	autoMachine string
	autoSession string
}

// NewHardBrakeTarget constructs a HardBrakeTarget for itemID.
func NewHardBrakeTarget(itemID, why, twinMachine, twinSession, autoMachine, autoSession string) HardBrakeTarget {
	return HardBrakeTarget{
		itemID:      itemID,
		why:         why,
		twinMachine: twinMachine,
		twinSession: twinSession,
		autoMachine: autoMachine,
		autoSession: autoSession,
	}
}

func (t HardBrakeTarget) ItemID() string      { return t.itemID }
func (t HardBrakeTarget) Why() string         { return t.why }
func (t HardBrakeTarget) TwinMachine() string { return t.twinMachine }
func (t HardBrakeTarget) TwinSession() string { return t.twinSession }
func (t HardBrakeTarget) AutoMachine() string { return t.autoMachine }
func (t HardBrakeTarget) AutoSession() string { return t.autoSession }

// HasWork reports whether t names at least one session to interrupt or suppress.
func (t HardBrakeTarget) HasWork() bool {
	return t.itemID != "" && (t.twinSession != "" || t.autoSession != "")
}

// HardBrakeQueue stages post-commit hard-brake targets by item ID and maintains a short-lived suppression
// ledger so lingering approval cards cannot wake a closed Inbox twin or stopped auto-started Agent.
// All fields are unexported to satisfy library domain rules.
type HardBrakeQueue struct {
	mu         sync.Mutex
	pending    map[string]HardBrakeTarget
	suppressed map[string]time.Time
	inFlight   map[string]int
}

// Enqueue stages target for itemID, merging with any existing staged target so neither twin nor auto-agent info is lost.
func (q *HardBrakeQueue) Enqueue(target HardBrakeTarget) {
	if q == nil || !target.HasWork() {
		return
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.pending == nil {
		q.pending = make(map[string]HardBrakeTarget)
	}
	if prev, ok := q.pending[target.itemID]; ok {
		target = HardBrakeTarget{
			itemID:      target.itemID,
			why:         cmp.Or(target.why, prev.why),
			twinMachine: cmp.Or(target.twinMachine, prev.twinMachine),
			twinSession: cmp.Or(target.twinSession, prev.twinSession),
			autoMachine: cmp.Or(target.autoMachine, prev.autoMachine),
			autoSession: cmp.Or(target.autoSession, prev.autoSession),
		}
	}
	q.pending[target.itemID] = target
}

// Take removes and returns the staged target for itemID, if any.
func (q *HardBrakeQueue) Take(itemID string) (HardBrakeTarget, bool) {
	if q == nil || itemID == "" {
		return HardBrakeTarget{}, false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	t, ok := q.pending[itemID]
	if ok {
		delete(q.pending, itemID)
	}
	return t, ok
}

// Drop discards any staged target for itemID (for example after a rolled-back storage write).
func (q *HardBrakeQueue) Drop(itemID string) {
	if q == nil || itemID == "" {
		return
	}
	q.mu.Lock()
	delete(q.pending, itemID)
	q.mu.Unlock()
}

func suppressKey(machineID, sessionID string) string {
	return machineID + "\x00" + sessionID
}

// Suppress records sessionID as closed/braked until now+ttl so stale interaction cards are rejected immediately.
func (q *HardBrakeQueue) Suppress(machineID, sessionID string, now time.Time, ttl time.Duration) {
	if q == nil || sessionID == "" {
		return
	}
	if ttl <= 0 {
		ttl = DefaultHardBrakeSuppressionTTL
	}
	nowUTC := now.UTC()
	until := nowUTC.Add(ttl)
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.suppressed == nil {
		q.suppressed = make(map[string]time.Time)
	}
	k := suppressKey(machineID, sessionID)
	if prev, ok := q.suppressed[k]; !ok || until.After(prev) {
		q.suppressed[k] = until
	}
	if len(q.suppressed) > hardBrakeSuppressMaxEntries {
		for sk, exp := range q.suppressed {
			if !exp.After(nowUTC) {
				delete(q.suppressed, sk)
			}
		}
	}
}

// Unsuppress removes sessionID from the suppression ledger (e.g., when an item is reopened or an Agent is resumed).
func (q *HardBrakeQueue) Unsuppress(machineID, sessionID string) {
	if q == nil || sessionID == "" {
		return
	}
	q.mu.Lock()
	delete(q.suppressed, suppressKey(machineID, sessionID))
	delete(q.suppressed, suppressKey("", sessionID))
	q.mu.Unlock()
}

// IsSuppressed reports whether sessionID (matching exact machineID or machine-agnostic entry) is currently suppressed.
func (q *HardBrakeQueue) IsSuppressed(machineID, sessionID string, now time.Time) bool {
	if q == nil || sessionID == "" {
		return false
	}
	nowUTC := now.UTC()
	q.mu.Lock()
	defer q.mu.Unlock()
	if exp, ok := q.suppressed[suppressKey(machineID, sessionID)]; ok {
		if exp.After(nowUTC) {
			return true
		}
		delete(q.suppressed, suppressKey(machineID, sessionID))
	}
	if machineID != "" {
		if exp, ok := q.suppressed[suppressKey("", sessionID)]; ok {
			if exp.After(nowUTC) {
				return true
			}
			delete(q.suppressed, suppressKey("", sessionID))
		}
	}
	return false
}

// ClosedSessionInteractionResolution returns the fail-closed denial or dismissal resolution for an interaction
// arriving from a closed Inbox twin or hard-braked auto-started Agent.
func ClosedSessionInteractionResolution(kind string) (proto.Resolution, bool) {
	no := false
	switch kind {
	case proto.IxPermission:
		return proto.Resolution{Allow: &no}, true
	case proto.IxPlan:
		return proto.Resolution{Approve: &no}, true
	case proto.IxScreen, proto.IxQuestion, proto.IxElicitation:
		return proto.Resolution{Dismiss: true}, true
	default:
		return proto.Resolution{}, false
	}
}

// AutoAgentStoppedChainKey selects the localized inbox chain key recording that an auto-started Agent was stopped.
func AutoAgentStoppedChainKey(why string) string {
	switch why {
	case "self_replied", "replied":
		return "assistant-inbox_chain.auto_agent_stopped_replied"
	default:
		return "assistant-inbox_chain.auto_agent_stopped_closed"
	}
}

// HardBrakeSettleTrigger maps a closeHandling reason to the spawned-todo settle trigger.
func HardBrakeSettleTrigger(why string) string {
	switch why {
	case "self_replied", "replied":
		return "replied"
	default:
		return "archived"
	}
}

// AutoAgentStopEligible enforces the strict provenance and isolation boundary before stopping a downstream Agent.
func AutoAgentStopEligible(itemOpen, hasAutoSession, sameAsTwin, sharedByOtherOpenItem, sessionReachable, sessionFound, sessionIsAssistant, sessionBusy, hasBlockingTodo bool) bool {
	return !itemOpen && hasAutoSession && !sameAsTwin && !sharedByOtherOpenItem &&
		sessionReachable && sessionFound && !sessionIsAssistant && sessionBusy && !hasBlockingTodo
}

// ExtractCloseHardBrakeTarget builds a HardBrakeTarget from pre-wipe item agent state when at least one
// twin or auto-started downstream Agent session needs interruption or approval suppression.
func ExtractCloseHardBrakeTarget(
	itemID, why, twinMachine, twinSession string,
	hasAutoNotify, autoStopped bool,
	autoMachine, autoSession string,
	handlingAgent bool,
	latestMachine, latestSession string,
) (HardBrakeTarget, bool) {
	am, as := "", ""
	if hasAutoNotify && !autoStopped {
		am, as = autoMachine, autoSession
		if as == "" && handlingAgent && latestSession != "" {
			am, as = cmp.Or(am, latestMachine), latestSession
		}
	}
	t := NewHardBrakeTarget(itemID, why, twinMachine, twinSession, am, as)
	return t, t.HasWork()
}

// FlushHardBrakes drains committed hard-brake targets for items, dropping failed writes
// and rows that reopened, and suppressing twin sessions immediately upon commit.
func FlushHardBrakes[T any](
	q *HardBrakeQueue,
	items []T,
	idOf func(T) string,
	isOpen func(string) bool,
	failed map[string]bool,
	now time.Time,
) []HardBrakeTarget {
	if q == nil || len(items) == 0 {
		return nil
	}
	var plans []HardBrakeTarget
	for _, it := range items {
		id := idOf(it)
		if id == "" {
			continue
		}
		if failed[id] || isOpen(id) {
			q.Drop(id)
			continue
		}
		if t, ok := q.Take(id); ok {
			if t.TwinSession() != "" {
				q.Suppress(t.TwinMachine(), t.TwinSession(), now, DefaultHardBrakeSuppressionTTL)
			}
			plans = append(plans, t)
		}
	}
	return plans
}

// RejectMatchingInteractions denies or dismisses every pending interaction matching (machine, session).
func RejectMatchingInteractions(
	pending []proto.Interaction,
	machine, session string,
	sameMachine func(a, b string) bool,
	resolve func(id string, res proto.Resolution) error,
) bool {
	rejected := false
	for _, ix := range pending {
		if ix.SessionID != session || (machine != "" && !sameMachine(ix.MachineID, machine)) {
			continue
		}
		if res, ok := ClosedSessionInteractionResolution(ix.Kind); ok && resolve(ix.ID, res) == nil {
			rejected = true
		}
	}
	return rejected
}

// SessionBusy reports whether a session snapshot is currently executing or blocked on an interaction.
func SessionBusy(sess proto.Session) bool {
	return sess.Status == proto.StatusWorking || sess.Status == proto.StatusBlocked || sess.PendingInteractions > 0
}

// SessionSharedByOtherOpen reports whether any open item other than itemID references autoSid.
func SessionSharedByOtherOpen[K comparable, I any](items map[K]I, itemID string, matches func(I) bool) bool {
	for _, o := range items {
		if matches(o) {
			return true
		}
	}
	return false
}

// IsSessionBraking reports whether a post-commit hard brake is actively executing for (machineID, sessionID).
func (q *HardBrakeQueue) IsSessionBraking(machineID, sessionID string) bool {
	if q == nil || sessionID == "" {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.inFlight[suppressKey(machineID, sessionID)] > 0 {
		return true
	}
	return machineID != "" && q.inFlight[suppressKey("", sessionID)] > 0
}

// BreakerSnapshots returns read-only snapshots of active in-flight hard brakes and approval suppressions.
func (q *HardBrakeQueue) BreakerSnapshots(now time.Time) []breakerreg.Snapshot {
	if q == nil {
		return breakerreg.SummarizeClosed("assistant.inbox_hardbrake", nil, breakerreg.DefaultMaxActive)
	}
	if now.IsZero() {
		now = time.Now()
	}
	nowUTC := now.UTC()
	q.mu.Lock()
	var active []breakerreg.Snapshot
	for k, n := range q.inFlight {
		if n > 0 {
			active = append(active, breakerreg.NewSnapshot("assistant.inbox_hardbrake", strings.TrimPrefix(strings.ReplaceAll(k, "\x00", "/"), "/"), breakerreg.StateOpen, time.Time{}, "hard_brake_in_flight"))
		}
	}
	for k, exp := range q.suppressed {
		if exp.After(nowUTC) {
			active = append(active, breakerreg.NewSnapshot("assistant.inbox_hardbrake", strings.TrimPrefix(strings.ReplaceAll(k, "\x00", "/"), "/"), breakerreg.StatePaused, time.Time{}, "approval_suppressed"))
		}
	}
	q.mu.Unlock()
	return breakerreg.SummarizeClosed("assistant.inbox_hardbrake", active, breakerreg.DefaultMaxActive)
}

func (q *HardBrakeQueue) beginBrake(machineID, sessionID string) {
	if q == nil || sessionID == "" {
		return
	}
	q.mu.Lock()
	if q.inFlight == nil {
		q.inFlight = make(map[string]int)
	}
	q.inFlight[suppressKey(machineID, sessionID)]++
	q.mu.Unlock()
}

func (q *HardBrakeQueue) endBrake(machineID, sessionID string) {
	if q == nil || sessionID == "" {
		return
	}
	q.mu.Lock()
	k := suppressKey(machineID, sessionID)
	if q.inFlight[k] <= 1 {
		delete(q.inFlight, k)
	} else {
		q.inFlight[k]--
	}
	q.mu.Unlock()
}

// RunHardBrakes executes post-commit twin interruptions and auto-started downstream Agent stops via caller hooks.
func RunHardBrakes(
	plans []HardBrakeTarget,
	q *HardBrakeQueue,
	defaultMachine func() string,
	hasHub bool,
	rejectPending func(machine, session string) bool,
	probeSession func(machine, session string) (proto.Session, bool, bool),
	stopSession func(machine, session string, sess proto.Session) bool,
	checkAutoItem func(itemID, autoMachine, autoSession string) (itemOpen, shared bool),
	hasBlockingTodo func(itemID, twinSession, autoMachine, autoSession string) bool,
	recordChainStop func(itemID, why, autoMachine, autoSession string),
	settleSpawned func(itemID, trigger string),
	twinOwnedByOpen ...func(itemID, twinMachine, twinSession string) bool,
) {
	var checkTwinOwned func(itemID, twinMachine, twinSession string) bool
	if len(twinOwnedByOpen) > 0 {
		checkTwinOwned = twinOwnedByOpen[0]
	}
	for _, p := range plans {
		if sid := p.TwinSession(); sid != "" {
			machine := cmp.Or(p.TwinMachine(), defaultMachine())
			q.beginBrake(machine, sid)
			if checkTwinOwned == nil || !checkTwinOwned(p.ItemID(), machine, sid) {
				q.Suppress(machine, sid, time.Now(), DefaultHardBrakeSuppressionTTL)
				rejectPending(machine, sid)
				if hasHub {
					if sess, found, reachable := probeSession(machine, sid); reachable && found && !sess.Assistant {
						if checkTwinOwned == nil || !checkTwinOwned(p.ItemID(), machine, sid) {
							stopSession(machine, sid, sess)
						}
					}
				}
			}
			q.endBrake(machine, sid)
		}
		autoSid := p.AutoSession()
		if autoSid == "" {
			continue
		}
		autoMachine := cmp.Or(p.AutoMachine(), defaultMachine())
		itemOpen, shared := checkAutoItem(p.ItemID(), autoMachine, autoSid)
		if itemOpen || shared || autoSid == p.TwinSession() || !hasHub {
			continue
		}
		if hasBlockingTodo(p.ItemID(), p.TwinSession(), autoMachine, autoSid) {
			continue
		}
		sess, found, reachable := probeSession(autoMachine, autoSid)
		if !AutoAgentStopEligible(itemOpen, true, autoSid == p.TwinSession(), shared, reachable, found, sess.Assistant, SessionBusy(sess), false) {
			continue
		}
		q.Suppress(autoMachine, autoSid, time.Now(), DefaultHardBrakeSuppressionTTL)
		if stopSession(autoMachine, autoSid, sess) {
			recordChainStop(p.ItemID(), p.Why(), autoMachine, autoSid)
			settleSpawned(p.ItemID(), HardBrakeSettleTrigger(p.Why()))
		}
	}
}
