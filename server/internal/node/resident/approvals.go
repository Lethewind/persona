package resident

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"
)

// ApprovalTiming is the process-long permission ledger's TTL policy. Tests may
// shorten the idle abandonment window through the package variables; the
// values are read per operation so an override takes effect for the ledger
// instance every Node generation shares.
var (
	// PermDoneTTL retains settled permission results and completion receipts
	// briefly so a racing renewal poll or early turn/tool completion observes
	// the final outcome instead of opening a duplicate card.
	PermDoneTTL = 2 * time.Minute
	// PermIdleTTL cancels an unanswered plugin permission card when no renewal
	// arrives (Claude aborted the hook without emitting PostToolUse or
	// turn.complete).
	PermIdleTTL = 90 * time.Second
)

// PermID scopes a plugin permission request to one live Claude process and
// session so two concurrent processes generating the same req_id in the same
// millisecond never collide. It is comparable and used as a map key.
type PermID struct {
	sessionID string
	pid       int
	reqID     string
}

// NewPermID builds the ledger key for one (session, Claude process, request).
func NewPermID(sessionID string, pid int, reqID string) PermID {
	return PermID{sessionID: sessionID, pid: pid, reqID: reqID}
}

// SessionID returns the key's session.
func (i PermID) SessionID() string { return i.sessionID }

// PID returns the key's Claude process id.
func (i PermID) PID() int { return i.pid }

// ReqID returns the plugin request id.
func (i PermID) ReqID() string { return i.reqID }

// occurrenceKey is the stable string key for the cross-exec occurrence hint
// file. The NUL separators cannot occur in a validated session/request id.
func (i PermID) occurrenceKey() string {
	return i.sessionID + "\x00" + strconv.Itoa(i.pid) + "\x00" + i.reqID
}

// PermRequest is the node-free projection of one POST /permission request the
// ledger needs to open or join a card. Its fields stay unexported: the
// application ratchet counts exported-field records, and the node adapter is
// the only constructor.
type PermRequest struct {
	sessionID string
	pid       int
	reqID     string
	toolUseID string
	toolName  string
	agentID   string
	permKey   string
}

// NewPermRequest builds a permission ledger request.
func NewPermRequest(sessionID string, pid int, reqID, toolUseID, toolName, agentID, permKey string) PermRequest {
	return PermRequest{
		sessionID: sessionID, pid: pid, reqID: reqID, toolUseID: toolUseID,
		toolName: toolName, agentID: agentID, permKey: permKey,
	}
}

// Perm is one pending or settled Claude plugin permission request. It owns the
// renewable long-poll signal, the idle abandonment timer and the cancellation
// handle of the ask arm.
//
// A Perm outlives every Node generation: a reconnect re-arms the same Perm
// under the new Connection while preserving its stable interaction identity.
// Its state machine is the extracted, generation-aware form of the former
// node-root ccPluginPerm.
type Perm struct {
	id        PermID
	reqID     string
	sessionID string
	pid       int
	toolUseID string
	toolName  string
	agentID   string
	permKey   string
	createdAt time.Time
	decided   *atomic.Bool

	mu        sync.Mutex
	waiters   int
	idleTimer *time.Timer
	cancel    context.CancelFunc

	// arm is the epoch of the running or last ask goroutine. Re-arming after a
	// node-gone retry increments it and installs a fresh ready signal.
	arm uint64
	// armLive reports that an ask goroutine is current for arm. A reconnect
	// poll must not start a second arm while one is still live.
	armLive bool
	// retry signals that the last arm ended because its Connection went away;
	// the entry is still unanswered and the next poll re-arms it.
	retry bool

	done     bool
	doneAt   time.Time
	action   string // "decide", "passthrough", or "retry"
	decision map[string]any
	ready    chan struct{}
	// readyClosed says the current ready channel was already closed by this
	// arm's finish/retry/cancel. ReopenForNextGeneration replaces the channel
	// and clears it, so a terminal cancel racing a retry can never close twice.
	readyClosed bool
}

func newPerm(req PermRequest, now time.Time) *Perm {
	return &Perm{
		id:        NewPermID(req.sessionID, req.pid, req.reqID),
		reqID:     req.reqID,
		sessionID: req.sessionID,
		pid:       req.pid,
		toolUseID: req.toolUseID,
		toolName:  req.toolName,
		agentID:   req.agentID,
		permKey:   req.permKey,
		createdAt: now,
		decided:   &atomic.Bool{},
		arm:       1,
		armLive:   true,
		ready:     make(chan struct{}),
	}
}

// ID returns the ledger key.
func (p *Perm) ID() PermID { return p.id }

// ReqID returns the plugin request id.
func (p *Perm) ReqID() string { return p.reqID }

// SessionID returns the Claude session id.
func (p *Perm) SessionID() string { return p.sessionID }

// PID returns the Claude process id.
func (p *Perm) PID() int { return p.pid }

// ToolUseID returns the tool-use identity, when known.
func (p *Perm) ToolUseID() string { return p.toolUseID }

// ToolName returns the tool being authorized.
func (p *Perm) ToolName() string { return p.toolName }

// AgentID returns the Claude agent id.
func (p *Perm) AgentID() string { return p.agentID }

// PermKey returns the canonical permission key used by terminal-hook dedupe.
func (p *Perm) PermKey() string { return p.permKey }

// CreatedAt returns when the request was first observed.
func (p *Perm) CreatedAt() time.Time { return p.createdAt }

// Decided returns the terminal-decision marker shared with the hook authorizer
// context. hooks.TerminalDecision is an alias for atomic.Bool, so the returned
// pointer is the same type the node adapter puts in the ask context.
func (p *Perm) Decided() *atomic.Bool { return p.decided }

// AttachCancel records the ask arm's cancellation. It returns false when the
// entry already reached a terminal outcome before its goroutine started.
func (p *Perm) AttachCancel(cancel context.CancelFunc) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done {
		return false
	}
	p.cancel = cancel
	return true
}

// closeReadyLocked closes the current wait signal exactly once. Caller holds p.mu.
func (p *Perm) closeReadyLocked() {
	if !p.readyClosed {
		p.readyClosed = true
		close(p.ready)
	}
}

// Finish records a final outcome and wakes every long-poll waiting on this arm.
// It is idempotent for the same arm; a re-armed entry has a fresh ready channel.
func (p *Perm) Finish(action string, decision map[string]any) {
	p.mu.Lock()
	if p.done {
		p.mu.Unlock()
		return
	}
	p.done = true
	p.doneAt = time.Now()
	p.action = action
	p.decision = decision
	p.armLive = false
	if p.idleTimer != nil {
		p.idleTimer.Stop()
		p.idleTimer = nil
	}
	p.closeReadyLocked()
	p.mu.Unlock()
}

// FinishRetry ends the current arm after its Connection vanished without an
// answer. It wakes waiters with the retry action but leaves the entry open so
// the next generation's poll re-arms it under the same interaction identity.
//
// When no long-poll is attached (the Connection died in the gap between polls
// or after a poll timed out), the idle abandonment timer is re-armed here: the
// last LeaveWait already ran, so nothing else would schedule abandonment and a
// Claude process that exits or never retries would otherwise leave a permanent
// done=false ghost that suppresses status recovery and fallback cards. A poll
// that is still attached drains the retry and its LeaveWait arms the timer.
func (p *Perm) FinishRetry() {
	p.mu.Lock()
	if p.done {
		p.mu.Unlock()
		return
	}
	p.armLive = false
	p.retry = true
	p.action = "retry"
	if p.idleTimer != nil {
		p.idleTimer.Stop()
		p.idleTimer = nil
	}
	p.closeReadyLocked()
	if p.waiters == 0 {
		p.armIdleLocked()
	}
	p.mu.Unlock()
}

// armIdleLocked schedules idle abandonment tagged with the current arm epoch.
// The callback re-checks the epoch and waiter count so a timer that races a
// replacement arm cannot cancel the new ask. Caller holds p.mu.
func (p *Perm) armIdleLocked() {
	if p.done || p.idleTimer != nil {
		return
	}
	epoch := p.arm
	p.idleTimer = time.AfterFunc(PermIdleTTL, func() { p.abandonIdle(epoch) })
}

// abandonIdle settles an unattended entry as passthrough exactly when the timer
// still matches the arm it was armed for and no poll has re-attached. It never
// allows; the call hands the tool back to Claude's own terminal dialog.
func (p *Perm) abandonIdle(epoch uint64) {
	p.mu.Lock()
	if p.done || p.waiters > 0 || p.arm != epoch {
		p.mu.Unlock()
		return
	}
	cancel := p.cancel
	p.done = true
	p.doneAt = time.Now()
	p.action = "passthrough"
	p.decision = nil
	p.armLive = false
	if p.idleTimer != nil {
		p.idleTimer.Stop()
		p.idleTimer = nil
	}
	p.closeReadyLocked()
	p.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// ReopenForNextGeneration installs a fresh wait signal after a retry arm and
// marks the entry ready for a new ask goroutine. It returns false when the
// entry has a live arm or a terminal outcome, in which case the caller must not
// start another ask.
func (p *Perm) ReopenForNextGeneration() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.done || p.armLive || !p.retry {
		return false
	}
	// A replacement arm owns the entry now: cancel any abandonment timer the
	// retry gap armed. The arm epoch bump also invalidates a timer callback
	// that already raced past Stop.
	if p.idleTimer != nil {
		p.idleTimer.Stop()
		p.idleTimer = nil
	}
	p.arm++
	p.armLive = true
	p.retry = false
	p.action = ""
	p.decision = nil
	p.ready = make(chan struct{})
	p.readyClosed = false
	return true
}

// CancelAsPassthrough cancels the ask as though the terminal or the node
// decided to hand the call back to Claude.
func (p *Perm) CancelAsPassthrough() { p.CancelWithReason(false) }

// CancelWithReason settles the entry as passthrough and cancels the live ask.
// A verified computer-side approval (terminal=true) also marks the shared
// terminal-decision flag so the card history records answered_by terminal.
func (p *Perm) CancelWithReason(terminal bool) {
	p.mu.Lock()
	alreadyDone := p.done
	cancel := p.cancel
	if !alreadyDone {
		if terminal && p.decided != nil {
			p.decided.Store(true)
		}
		p.done = true
		p.doneAt = time.Now()
		p.action = "passthrough"
		p.decision = nil
		p.armLive = false
		if p.idleTimer != nil {
			p.idleTimer.Stop()
			p.idleTimer = nil
		}
		p.closeReadyLocked()
	}
	p.mu.Unlock()
	if !alreadyDone && cancel != nil {
		cancel()
	}
}

// Outcome returns the current action, decision and terminal flag.
func (p *Perm) Outcome() (action string, decision map[string]any, done bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.action, p.decision, p.done
}

// Ready returns the signal closed when the current arm finishes or asks for a
// retry. Callers must obtain it after acquiring the entry for the arm they wait
// on; ReopenForNextGeneration replaces it for a later arm.
func (p *Perm) Ready() <-chan struct{} {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.ready
}

// EnterWait counts one renewable long-poll and cancels any idle timer while a
// poll is attached.
func (p *Perm) EnterWait() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.waiters++
	if p.idleTimer != nil {
		p.idleTimer.Stop()
		p.idleTimer = nil
	}
}

// LeaveWait drops one poll and arms the idle abandonment timer once no poll
// remains.
func (p *Perm) LeaveWait() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.waiters > 0 {
		p.waiters--
	}
	if p.waiters == 0 && !p.done && p.idleTimer == nil {
		p.armIdleLocked()
	}
}

// PermCompleteRequest matches a permission-done receipt against open entries.
// All fields are unexported; NewPermCompleteRequest is the adapter constructor.
type PermCompleteRequest struct {
	sessionID    string
	pid          int
	reqID        string
	reqIDs       []string
	toolUseID    string
	agentID      string
	toolName     string
	permKey      string
	turnComplete bool
}

// NewPermCompleteRequest builds a completion receipt projection.
func NewPermCompleteRequest(sessionID string, pid int, reqID string, reqIDs []string, toolUseID, agentID, toolName, permKey string, turnComplete bool) PermCompleteRequest {
	return PermCompleteRequest{
		sessionID: sessionID, pid: pid, reqID: reqID, reqIDs: reqIDs,
		toolUseID: toolUseID, agentID: agentID, toolName: toolName,
		permKey: permKey, turnComplete: turnComplete,
	}
}

// PermLedger is the process-long authority for Claude plugin permission
// requests: open entries, recently completed request ids and recently completed
// tool-use ids. Every Node generation in a Resident process shares one ledger,
// so a reconnect or in-process window switch finds the same pending request
// and interaction identity instead of a fresh empty table.
//
// Lock order: the ledger mutex is taken first; entry mutexes are taken while
// the ledger lock is held for snapshot scans, matching the former registry
// lock -> entry lock order. No blocking wait, RPC or disk IO happens under
// either lock. The occurrence-store mutex is never taken while the ledger
// mutex is held: Acquire reads the hint before locking and writes it only
// after unlocking, so a flush fsync cannot block other ledger operations.
type PermLedger struct {
	mu             sync.Mutex
	perms          map[PermID]*Perm
	completedReqs  map[PermID]time.Time
	completedTools map[string]time.Time
	// occ optionally preserves each occurrence's first-created timestamp across
	// a hot-upgrade exec that rebuilds this ledger from empty memory. Nil for
	// standalone/test ledgers that do not cross a process boundary.
	occ *permOccurrenceStore
}

// NewPermLedger returns an empty in-memory ledger without cross-exec persistence.
func NewPermLedger() *PermLedger { return &PermLedger{} }

// NewPermLedgerWithOccurrences returns a ledger that reuses the original
// CreatedAt recorded at path across an exec. The path is supplied by the node
// assembly (path layout stays in the node package); the store is a best-effort
// recovery hint and never decides allow/deny. An empty path yields a plain
// in-memory ledger.
func NewPermLedgerWithOccurrences(path string) *PermLedger {
	l := NewPermLedger()
	if path != "" {
		l.occ = newPermOccurrenceStore(path)
	}
	return l
}

// Acquire is the idempotent entry point for a /permission poll. It returns the
// entry to wait on, startAsk reporting whether the caller must spawn the ask
// goroutine for this arm, and alreadyDone reporting a request whose completion
// receipt is still inside the retention window (the caller answers
// passthrough immediately).
//
// A live arm never gets a second ask goroutine. An arm that ended in retry
// because its Connection was lost is reopened exactly once here and the caller
// starts the replacement ask under the current Node.
func (l *PermLedger) Acquire(req PermRequest, now time.Time) (entry *Perm, startAsk, alreadyDone bool) {
	id := NewPermID(req.sessionID, req.pid, req.reqID)

	// Serve every in-memory fast path before touching the occurrence store. A
	// renewal /permission poll for a live or recently settled request must not
	// queue behind occ.mu: a concurrent remember can hold that lock across
	// flushLocked's blocking private-file fsync. The fast path runs under l.mu
	// and returns with no occurrence lookup.
	l.mu.Lock()
	entry, startAsk, alreadyDone, hit := l.acquireFastPathLocked(id, req, now)
	l.mu.Unlock()
	if hit {
		return entry, startAsk, alreadyDone
	}

	// This is a genuine new occurrence. Recover its original first-created
	// timestamp outside the ledger lock so the occurrence lock and disk IO never
	// nest under l.mu (the #35074 lock coupling). recall only reads the hint
	// map; the first timestamp for a key is stable, so reading it here never
	// changes which occurrence wins.
	createdAt := now
	if l.occ != nil {
		if saved, ok := l.occ.recall(id.occurrenceKey()); ok && !saved.IsZero() {
			createdAt = saved
		}
	}

	// A concurrent Acquire for the same id may have inserted while we waited on
	// occ.mu. Re-run the fast path under l.mu so check-and-insert stays atomic
	// and only the winning call starts an ask arm.
	l.mu.Lock()
	entry, startAsk, alreadyDone, hit = l.acquireFastPathLocked(id, req, now)
	if hit {
		l.mu.Unlock()
		return entry, startAsk, alreadyDone
	}
	if l.perms == nil {
		l.perms = map[PermID]*Perm{}
	}
	// createdAt was recovered before l.mu was taken, so no occurrence-store lock
	// or disk IO is reached under the ledger lock.
	entry = newPerm(req, createdAt)
	l.perms[id] = entry
	l.mu.Unlock()

	// Persist outside the ledger lock so the atomic file write cannot block
	// other ledger operations. Durability is required before the exec, which the
	// upgrade reaches only after the request has been observed.
	if l.occ != nil {
		l.occ.remember(id.occurrenceKey(), createdAt)
	}
	return entry, true, false
}

// acquireFastPathLocked applies pruning and the in-memory hit paths. It returns
// hit=false when the request is still a genuinely new occurrence that needs an
// occurrence timestamp and insertion. The caller holds l.mu for the whole call.
func (l *PermLedger) acquireFastPathLocked(id PermID, req PermRequest, now time.Time) (entry *Perm, startAsk, alreadyDone, hit bool) {
	l.pruneLocked(now)
	if existing, ok := l.perms[id]; ok {
		existing.mu.Lock()
		done := existing.done
		retry := existing.retry
		armLive := existing.armLive
		existing.mu.Unlock()
		switch {
		case done:
			// A settled entry inside its retention window replays the outcome.
			return existing, false, false, true
		case retry && !armLive:
			// Reopen under the ledger lock so a concurrent Acquire cannot observe
			// the retry window and start a second arm.
			reopened := existing.ReopenForNextGeneration()
			return existing, reopened, false, true
		default:
			// A live arm owns the card; this renewal only waits.
			return existing, false, false, true
		}
	}
	if at, ok := l.completedReqs[id]; ok && now.Sub(at) <= PermDoneTTL {
		return nil, false, true, true
	}
	if req.toolUseID != "" {
		key := req.sessionID + "\x00" + req.toolUseID
		if at, ok := l.completedTools[key]; ok && now.Sub(at) <= PermDoneTTL {
			return nil, false, true, true
		}
	}
	return nil, false, false, false
}

// Lookup returns the open entry for a key, or nil. Test and routing helpers use
// it; production polling goes through Acquire.
func (l *PermLedger) Lookup(id PermID) *Perm {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.perms[id]
}

// pruneLocked removes expired settled entries and completion receipts.
func (l *PermLedger) pruneLocked(now time.Time) {
	for id, p := range l.perms {
		p.mu.Lock()
		expired := p.done && now.Sub(p.doneAt) > PermDoneTTL
		p.mu.Unlock()
		if expired {
			delete(l.perms, id)
		}
	}
	for id, at := range l.completedReqs {
		if now.Sub(at) > PermDoneTTL {
			delete(l.completedReqs, id)
		}
	}
	for k, at := range l.completedTools {
		if now.Sub(at) > PermDoneTTL {
			delete(l.completedTools, k)
		}
	}
}

// Complete records completion receipts and returns the distinct open entries
// matching the receipt, oldest first. The caller cancels each returned entry
// outside the ledger lock so cancellation never runs under it.
func (l *PermLedger) Complete(req PermCompleteRequest, now time.Time) []*Perm {
	var matched []*Perm
	seen := map[PermID]bool{}
	add := func(p *Perm) {
		if p != nil && !seen[p.id] {
			seen[p.id] = true
			matched = append(matched, p)
		}
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked(now)
	recordReq := func(rid string) {
		if !validPermReqID(rid) {
			return
		}
		if l.completedReqs == nil {
			l.completedReqs = map[PermID]time.Time{}
		}
		l.completedReqs[NewPermID(req.sessionID, req.pid, rid)] = now
	}
	if req.reqID != "" {
		recordReq(req.reqID)
	}
	for _, rid := range req.reqIDs {
		recordReq(rid)
	}
	if req.toolUseID != "" {
		if l.completedTools == nil {
			l.completedTools = map[string]time.Time{}
		}
		l.completedTools[req.sessionID+"\x00"+req.toolUseID] = now
	}
	if req.reqID != "" {
		add(l.perms[NewPermID(req.sessionID, req.pid, req.reqID)])
	}
	for _, rid := range req.reqIDs {
		add(l.perms[NewPermID(req.sessionID, req.pid, rid)])
	}
	if req.toolUseID != "" {
		for _, p := range l.perms {
			if p.sessionID == req.sessionID && p.pid == req.pid && p.toolUseID == req.toolUseID {
				add(p)
			}
		}
	}
	if req.turnComplete && req.reqID == "" && len(req.reqIDs) == 0 {
		for _, p := range l.perms {
			if p.sessionID == req.sessionID && p.pid == req.pid && p.agentID == req.agentID {
				add(p)
			}
		}
	}
	if len(matched) == 0 && req.toolName != "" && req.reqID == "" && len(req.reqIDs) == 0 {
		var unpaired []*Perm
		for _, p := range l.perms {
			if p.sessionID == req.sessionID && p.pid == req.pid && p.toolUseID == "" && p.permKey == req.permKey {
				_, _, done := p.Outcome()
				if !done {
					unpaired = append(unpaired, p)
				}
			}
		}
		if len(unpaired) == 1 {
			add(unpaired[0])
		}
	}
	sortPermsByCreated(matched)
	return matched
}

// CancelSession returns every open entry for one session and process. The
// caller cancels the returned entries after releasing the ledger lock.
func (l *PermLedger) CancelSession(sessionID string, pid int) []*Perm {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []*Perm
	for _, p := range l.perms {
		if p.sessionID == sessionID && (pid <= 0 || p.pid == pid) {
			out = append(out, p)
		}
	}
	return out
}

// HasActive reports whether sessionID currently has an unanswered permission.
func (l *PermLedger) HasActive(sessionID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, p := range l.perms {
		if p.sessionID != sessionID {
			continue
		}
		_, _, done := p.Outcome()
		if !done {
			return true
		}
	}
	return false
}

// CoversAsk reports whether an active AskUserQuestion request already covers
// (sessionID, toolUseID).
func (l *PermLedger) CoversAsk(sessionID, toolUseID string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, p := range l.perms {
		if p.sessionID != sessionID || p.toolName != askToolName {
			continue
		}
		_, _, done := p.Outcome()
		if done {
			continue
		}
		if p.toolUseID == "" || (toolUseID != "" && p.toolUseID == toolUseID) {
			return true
		}
	}
	return false
}

// BackgroundPendingToolUseIDs unions the node's live permission-ledger ids with the hook ask table's ids for one
// session, deduplicated. It is the O(1) in-memory boundary the transcript background fold uses; it performs no
// transcript or database scan.
func BackgroundPendingToolUseIDs(ledger *PermLedger, asks interface{ PendingToolUseIDs(string) []string }, sessionID string) []string {
	var ids []string
	seen := map[string]bool{}
	add := func(id string) {
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if asks != nil {
		for _, id := range asks.PendingToolUseIDs(sessionID) {
			add(id)
		}
	}
	if ledger != nil {
		for _, id := range ledger.PendingToolUseIDsForSession(sessionID) {
			add(id)
		}
	}
	return ids
}

// PendingToolUseIDsForSession returns the distinct tool-use ids of the session's unanswered permission entries,
// for O(1) background-fold safety (no scan of transcript or database).
func (l *PermLedger) PendingToolUseIDsForSession(sessionID string) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for _, p := range l.perms {
		if p.sessionID != sessionID || p.toolUseID == "" {
			continue
		}
		_, _, done := p.Outcome()
		if done {
			continue
		}
		if !slices.Contains(out, p.toolUseID) {
			out = append(out, p.toolUseID)
		}
	}
	return out
}

// Len returns the number of open entries (tests and diagnostics).
func (l *PermLedger) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.perms)
}

// NewPermForTest builds an unresolved entry for white-box tests. Production
// code constructs entries only through Acquire.
func NewPermForTest(req PermRequest, now time.Time) *Perm { return newPerm(req, now) }

// SeedForTest inserts p directly into the ledger for white-box tests.
func (l *PermLedger) SeedForTest(p *Perm) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.perms == nil {
		l.perms = map[PermID]*Perm{}
	}
	l.perms[p.id] = p
}

// permOccurrenceRetention bounds how long a first-created occurrence stays in
// the cross-exec hint file. A plugin permission card lives at most
// nodeclient.HookTimeout (30m) and the upgrade exec is reached within seconds,
// so two hours is ample; older hints are compacted away. The file sits under
// the node's excluded run/ coordination tree, is private, and is rebuildable
// state rather than backup data.
const permOccurrenceRetention = 2 * time.Hour

// permOccurrenceStore is the tiny durable map of PermID key -> first CreatedAt
// that lets a ledger rebuilt by a hot-upgrade exec replay the original
// occurrence timestamp. It is a best-effort hint: a missing, unreadable or
// corrupt file yields an empty map and the ledger mints a fresh timestamp
// (the pre-fix behaviour), never an allow.
type permOccurrenceStore struct {
	path string
	mu   sync.Mutex
	mem  map[string]time.Time
}

func newPermOccurrenceStore(path string) *permOccurrenceStore {
	s := &permOccurrenceStore{path: path, mem: map[string]time.Time{}}
	s.load() // best effort; the constructor runs outside ledger locks
	return s
}

// load reads the hint file once. Any failure leaves the empty map.
func (s *permOccurrenceStore) load() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.mem == nil {
		s.mem = map[string]time.Time{}
	}
	b, err := os.ReadFile(s.path)
	if err != nil || len(b) == 0 {
		return
	}
	var raw map[string]time.Time
	if err := json.Unmarshal(b, &raw); err != nil {
		return
	}
	cutoff := time.Now().Add(-permOccurrenceRetention)
	for key, at := range raw {
		if !at.IsZero() && at.After(cutoff) {
			s.mem[key] = at
		}
	}
}

// recall returns the persisted first timestamp for key.
func (s *permOccurrenceStore) recall(key string) (time.Time, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.mem[key]
	return at, ok
}

// remember upserts key and atomically persists the map. An unchanged value is
// not rewritten. Persistence errors are ignored: losing the hint only degrades
// to a fresh timestamp and never grants a decision.
func (s *permOccurrenceStore) remember(key string, at time.Time) {
	if s.path == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if cur, ok := s.mem[key]; ok && cur.Equal(at) {
		return
	}
	s.mem[key] = at
	s.compactLocked(time.Now())
	s.flushLocked()
}

// compactLocked drops hints older than the retention window.
func (s *permOccurrenceStore) compactLocked(now time.Time) {
	cutoff := now.Add(-permOccurrenceRetention)
	for key, at := range s.mem {
		if at.Before(cutoff) {
			delete(s.mem, key)
		}
	}
}

// flushLocked atomically replaces the hint file. Caller holds s.mu.
func (s *permOccurrenceStore) flushLocked() {
	b, err := json.Marshal(s.mem)
	if err != nil {
		return
	}
	_ = WritePrivateFile(s.path, b)
}
