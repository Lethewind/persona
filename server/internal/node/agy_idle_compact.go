package node

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	assistantguest "github.com/nwverse/persona/server/internal/node/assistant/guest"
	"github.com/nwverse/persona/server/internal/node/compactbeforeinput"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

type agyRuntimeSnapshot struct {
	host *runtimeConn
	row  proto.Session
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
		pending := h.ready && agy.IdleRuntime(cmp.Or(h.hello.Agent, h.hello.Runtime)) && h.hello.Runtime == rt && !h.sessionsListed
		h.mu.Unlock()
		if pending {
			return true
		}
	}
	return false
}

// The ledger of Antigravity's automatic compactions, its thresholds and its timing are agy.IdleCompactor's. What follows
// runs its steps: it reads the connection, the session record and the account gate, takes the write lock and starts the
// compaction. The ledger's own lock is never held around any of them.

// agyIdleOpen reports whether h is an open connection of a runtime whose sessions compact when idle.
func agyIdleOpen(h *runtimeConn) bool {
	return h != nil && h.peer != nil && !runtimeConnClosed(h) && agy.IdleRuntime(h.agent())
}

// ownsAgyIdle reports whether h is the current owner of session id. Several companions can list the same one.
func (n *Node) ownsAgyIdle(h *runtimeConn, id string) bool {
	return n.runtimes == nil || n.runtimes.ownerOf(id) == h
}

func (n *Node) agyIdleHardLimit(row proto.Session) int {
	return n.agyContextWindowFor(&row, row.Model, int(row.ContextWindow), int(row.ContextTokens))
}

func (n *Node) agyIdleAssistant(id string) bool {
	if n.state != nil {
		if st, _ := n.state.Get(id); st.RuntimeAssistant() || st.TaskExecution() || st.IsMain() {
			return true
		}
	}
	return n.isAssistantSession(id)
}

func (n *Node) agyIdleLimits(id string) agy.IdleThresholds {
	return agy.IdleLimits(n.agyIdleCompactionPolicy(), id, n.agyIdleAssistant(id))
}

func (n *Node) agyIdleManaged(id string) bool {
	if n.isAssistantSession(id) || n.runtimes.wasStarted(id) {
		return true
	}
	if n.state != nil {
		if _, ok := n.state.Get(id); ok {
			return true
		}
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.listPolicy.KeepHas(id)
}

// agyIdleGuarded reports whether what the node knows of session id keeps an automatic compaction away: a guest or room
// session, a retired segment, running tasks, or a terminal or swarm that works in the same conversation.
func (n *Node) agyIdleGuarded(id, cwd string, checkGuestCwd bool) bool {
	if n.state != nil {
		if !n.recordsLoaded() {
			return true
		}
		if _, revoked := n.state.RevokedGuestKind(id); revoked {
			return true
		}
		if _, ok := n.state.HasGuestRoomID(id); ok {
			return true
		}
		if st, ok := n.state.Get(id); ok && (st.SegmentRetired() || len(st.Tasks()) > 0 || st.IsSubagent() ||
			st.Guest() != nil || strings.TrimSpace(st.GuestKind()) != "" || st.GuestRoomID() != "" || st.RevokedGuestRoomID() != "") {
			return true
		}
	}
	if checkGuestCwd {
		if isGuest, _, _, _, _ := n.guests(nil).Lookup(id, cwd, false); isGuest {
			return true
		}
	}
	if _, _, held := n.agyOpenIn(id); held {
		return true
	}
	return n.agySwarmWorks(id)
}

// agySessionSafeIdle reports whether row's session is at rest and h's, so an automatic compaction may touch it.
// checkGuestCwd additionally rules out a guest session resolved by its working directory.
func (n *Node) agySessionSafeIdle(h *runtimeConn, row proto.Session, checkGuestCwd bool) bool {
	id := row.SessionID
	return agyIdleOpen(h) && agy.RowSafeIdle(row) && !n.reload.Preparing() && n.ownsAgyIdle(h, id) &&
		n.agyIdleManaged(id) && n.runtimes.activeCompaction(id) == nil && !n.segmentHasInteraction(id) &&
		!n.agyIdleGuarded(id, row.Cwd, checkGuestCwd)
}

// agyIdleReady is the match that lets row's session compact now; one with a zero threshold starts nothing.
func (n *Node) agyIdleReady(h *runtimeConn, row proto.Session, limits agy.IdleThresholds, now time.Time, proactive bool) (match agy.IdleMatch) {
	id, hardLimit := row.SessionID, 0
	if !proactive && limits.Assistant() {
		hardLimit = n.agyIdleHardLimit(row)
	}
	look := limits.Look(row, hardLimit, now, proactive)
	if !look.Due() || !agyIdleOpen(h) || !n.ownsAgyIdle(h, id) {
		return match
	}
	ready, retry := n.agyQuota.Ready(agyIdleQuotaScope(h, row), row, now)
	if !ready {
		return match
	}
	safe, saved := n.agySessionSafeIdle(h, row, true), n.state.AgyIdleMarkers(id)
	if runtimeConnClosed(h) || !n.ownsAgyIdle(h, id) {
		return match
	}
	match, save := n.agyIdle.Match(h, look, safe, retry, saved)
	n.state.ObserveAgyIdle(id, save)
	return match
}

// agyIdleRun is one admitted compaction: its attempt in the ledger and the account's permit, settled together.
type agyIdleRun struct {
	h       *runtimeConn
	row     proto.Session
	attempt agy.IdleAttempt
	permit  compactbeforeinput.AgyQuotaPermit
}

func (n *Node) beginAgyIdle(h *runtimeConn, row proto.Session, match agy.IdleMatch, now time.Time) (agyIdleRun, bool) {
	permit, ok := n.agyQuota.Reserve(agyIdleQuotaScope(h, row), now)
	if !ok {
		return agyIdleRun{}, false
	}
	// A reservation can cross a manager round trip. Recheck the owner before
	// marking the session or dispatching work to a superseded companion.
	if runtimeConnClosed(h) || !n.ownsAgyIdle(h, row.SessionID) {
		n.agyQuota.Finish(permit, row.SessionID, n.agyNow(), false, false)
		return agyIdleRun{}, false
	}
	return agyIdleRun{h: h, row: row, permit: permit, attempt: n.agyIdle.Begin(h, row.SessionID, match, permit.IsProbe(), now)}, true
}

// settleAgyIdle ends run. A rejected send and a later settlement drive the same retry policy.
func (n *Node) settleAgyIdle(run agyIdleRun, err error, trigger string) {
	id, now := run.row.SessionID, n.agyNow()
	stale := runtimeConnClosed(run.h) || !n.ownsAgyIdle(run.h, id)
	n.agyQuota.Finish(run.permit, id, now, err == nil && !stale, !stale && agy.QuotaFailure(err))
	row, _ := run.h.row(id)
	n.state.ObserveAgyIdle(id, n.agyIdle.Settle(id, run.attempt, stale, row.UpdatedAt, err, now))
	if agy.UnreadableError(err) {
		n.logger.Printf("agy %s: %s auto-compact skipped until activity (unreadable session): %v", id, trigger, err)
	} else if err != nil {
		n.logger.Printf("agy %s: %s auto-compact failed: %v", id, trigger, err)
	}
}

// runAgyIdleCompaction runs with a slot of the ledger already taken, which it hands to the settlement once the
// compaction starts, under the session's write lock as take gives it: the sweep's TryTake, or the turn end's TakeIdle.
func (n *Node) runAgyIdleCompaction(ctx context.Context, h *runtimeConn, id string, take func(string) (func(), bool)) {
	handOffSlot := false
	defer func() {
		if !handOffSlot {
			n.agyIdle.ReleaseSlot()
		}
	}()
	unlock, ok := take(id)
	if !ok {
		return
	}
	defer unlock()
	if ctx.Err() != nil || h == nil || runtimeConnClosed(h) || !n.ownsAgyIdle(h, id) {
		return
	}
	row, ok := h.row(id)
	if !ok {
		return
	}
	now, limits := n.agyNow(), n.agyIdleLimits(id)
	match := n.agyIdleReady(h, row, limits, now, true)
	if match.Threshold() == 0 {
		return
	}
	run, ok := n.beginAgyIdle(h, row, match, now)
	if !ok {
		return
	}
	compaction, err := n.startRuntimeCompactionLocked(ctx, h, id, limits.Assistant(), true, false)
	if err != nil {
		n.settleAgyIdle(run, err, "idle")
		return
	}
	n.logger.Printf("agy %s: idle %s with %d tokens (>= %d), auto-compacting warm=%t warm_window_expired=%t",
		id, match.IdleFor().Round(time.Second), row.ContextTokens, match.Threshold(), match.Warm(),
		!match.Warm() && now.Sub(row.UpdatedAt) > agy.WarmCompactMaxAge)
	handOffSlot = true
	go func() {
		defer n.agyIdle.ReleaseSlot()
		<-compaction.done
		n.settleAgyIdle(run, compaction.result(), "idle")
	}()
}

// observeAgySessions records every listed row's state, starts turn-end warm compactions, and forgets the sessions h
// stopped listing.
func (n *Node) observeAgySessions(h *runtimeConn, list []proto.Session) {
	if !agyIdleOpen(h) {
		return
	}
	now := n.agyNow()
	seen := make(map[string]bool, len(list))
	var ended []string
	for _, row := range list {
		id := row.SessionID
		// Only the current owner updates a session's state, so another companion cannot reset its latch or cooldown.
		if id == "" || !n.ownsAgyIdle(h, id) {
			continue
		}
		seen[id] = true
		safe, limits, saved := n.agySessionSafeIdle(h, row, false), n.agyIdleLimits(id), n.state.AgyIdleMarkers(id)
		// These read the disk: an older companion returning late must not overwrite a newer owner's state.
		if runtimeConnClosed(h) {
			return
		}
		if !n.ownsAgyIdle(h, id) {
			delete(seen, id)
			continue
		}
		turnEnded, save := n.agyIdle.Observe(h, row, safe, limits, saved, now)
		n.state.ObserveAgyIdle(id, save)
		if turnEnded {
			ended = append(ended, id)
		}
	}
	for _, id := range ended {
		if !n.agyIdle.TryAcquireSlot() {
			break // the reaper's sweep tries again while the turn is recent
		}
		go n.runAgyIdleCompaction(context.Background(), h, id, n.execution().TakeIdle)
	}
	n.dropAgyIdle(n.agyIdle.Unlisted(h, seen), false)
}

// dropAgyIdle forgets gone sessions no connection owns, unless the runtime they ran on is back and has not listed yet.
// listed also keeps those the recorded connection still has a row of.
func (n *Node) dropAgyIdle(gone []agy.IdleCandidate[*runtimeConn], listed bool) {
	n.agyIdle.Drop(slices.DeleteFunc(gone, func(g agy.IdleCandidate[*runtimeConn]) bool {
		h := g.Host()
		if owned := n.runtimes.ownerOf(g.ID()) != nil; owned || h == nil {
			return owned
		}
		_, row := h.row(g.ID())
		return listed && row && !runtimeConnClosed(h) || n.runtimes.hasUnlistedAgyRuntime(h.id())
	}))
}

// pruneAgyIdle moves live sessions to the connection that lists them now and forgets those no connection has.
func (n *Node) pruneAgyIdle(live map[string]*runtimeConn) {
	moved, gone := n.agyIdle.Reconcile(live)
	n.agyIdle.Adopt(slices.DeleteFunc(moved, func(m agy.IdleCandidate[*runtimeConn]) bool {
		return runtimeConnClosed(m.Host()) || !n.ownsAgyIdle(m.Host(), m.ID())
	}))
	n.dropAgyIdle(gone, true)
}

// sweepAgyIdleCompactions compacts the sessions whose context and safe-idle time have both crossed their thresholds.
func (n *Node) sweepAgyIdleCompactions(ctx context.Context, now time.Time) {
	if n.reload.Preparing() || n.runtimes == nil {
		return
	}
	snaps := n.runtimes.rowsOfAgent(agyAgent)
	n.agyQuota.Flush()
	live := make(map[string]*runtimeConn, len(snaps))
	for _, snap := range snaps {
		live[snap.row.SessionID] = snap.host
	}
	n.pruneAgyIdle(live)
	if !n.agyIdleCompactionPolicy().Enabled {
		return
	}
	for _, snap := range snaps {
		id := snap.row.SessionID
		if n.agyIdleReady(snap.host, snap.row, n.agyIdleLimits(id), now, true).Threshold() == 0 {
			continue
		}
		if !n.agyIdle.TryAcquireSlot() {
			break
		}
		go n.runAgyIdleCompaction(ctx, snap.host, id, n.execution().Writes().TryTake)
	}
}

// awaitSilentAgyCompaction waits for the checkpoint or end of an automatic silent compaction in flight, for example one
// the sweep started right before this input. A warm one, started at a turn's end, does not hold the input unless the
// context is close to the hard limit.
func (n *Node) awaitSilentAgyCompaction(ctx context.Context, h *runtimeConn, id string) error {
	active := n.runtimes.activeCompaction(id)
	if active == nil || !active.silent {
		return nil
	}
	if n.agyIdle.Warming(id) {
		if row, _ := h.row(id); !proto.ContextNearlyFull(int(row.ContextTokens), n.agyIdleHardLimit(row)) {
			return nil
		}
	}
	select {
	case <-active.checkpoint:
	case <-active.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

// agyIdleCompactBeforeInput compacts a safe-idle session over its idle thresholds, or an Assistant conversation close
// to its model's hard limit, before new input goes in. A failure is logged and never blocks the caller's message.
func (n *Node) agyIdleCompactBeforeInput(ctx context.Context, h *runtimeConn, id, text string, images []proto.Image, isAssistant, lockHeld bool) error {
	if h == nil || !agy.IdleRuntime(h.agent()) || id == "" || agy.SkipIdleInput(text, len(images)) {
		return nil
	}
	if err := n.awaitSilentAgyCompaction(ctx, h, id); err != nil {
		return err
	}
	if !lockHeld {
		defer n.execution().Writes().Take(id)()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err := n.awaitSilentAgyCompaction(ctx, h, id); err != nil {
			return err
		}
	}
	if err := n.agyRevokedGuest(id); err != nil {
		return err
	}
	if isGuest, _, _, _, _ := n.guests(nil).Lookup(id, "", false); isGuest {
		return nil
	}
	row, ok := h.row(id)
	if !ok {
		return nil
	}
	limits := agy.IdleLimits(n.agyIdleCompactionPolicy(), id, isAssistant || n.agyIdleAssistant(id))
	if _, err := n.compactAgyInput(ctx, h, row, limits, nil); err != nil && n.agyRevokedGuest(id) != nil {
		return err
	}
	return ctx.Err()
}

func (n *Node) agyRevokedGuest(id string) error {
	if n.state == nil {
		return nil
	}
	switch kind, revoked := n.state.RevokedGuestKind(id); {
	case !revoked:
		return nil
	case kind == sessionassistant.GuestMeeting:
		return assistantguest.ErrRoomRecord
	}
	return assistantguest.ErrAgent
}

// eligibleAgyCompact reports whether row on h may run an explicit require_idle_compact compaction before an input.
func (n *Node) eligibleAgyCompact(h *runtimeConn, row proto.Session) bool {
	return h != nil && agy.RowExplicitCompact(row) && localAgyCompactionRuntime(h) &&
		!n.agyIdleAssistant(row.SessionID) && n.agySessionSafeIdle(h, row, true)
}

// compactIdleAgyTask runs inside the delivery receipt and input lock. It owns
// only the maintenance prompt. The original send still owns the user's input.
func (n *Node) compactIdleAgyTask(ctx context.Context, h *runtimeConn, id string, gen, closeGen uint64) (string, error) {
	if h == nil {
		return "", agyCompactFailed(ctx, "a running, idle local task is required")
	}
	row, ok := h.row(id)
	live := func() bool {
		return ctx.Err() == nil && h.closeGenOf(id) == closeGen && n.ownsAgyIdle(h, id) && n.runtimes.ownsLiveAtGen(h, id, gen)
	}
	if !ok || !live() || !n.eligibleAgyCompact(h, row) {
		return "", agyCompactFailed(ctx, "a running, idle local task is required")
	}
	if !proto.ContextNearlyFull(int(row.ContextTokens), n.agyIdleHardLimit(row)) {
		return "", nil
	}
	return n.compactAgyInput(ctx, h, row, agy.ExplicitIdleLimits(row), live)
}

// compactAgyInput admits a compaction before an input and waits for it. The automatic path (live nil) lets the input in
// at a checkpoint. An explicit one verifies its owner again after the account's admission and waits for the matching
// final result.
func (n *Node) compactAgyInput(ctx context.Context, h *runtimeConn, row proto.Session, limits agy.IdleThresholds, live func() bool) (string, error) {
	id, now, explicit := row.SessionID, n.agyNow(), live != nil
	refuse := func(why string) (string, error) {
		if !explicit {
			return "", nil
		}
		return "", agyCompactFailed(ctx, why)
	}
	match := n.agyIdleReady(h, row, limits, now, false)
	if match.Threshold() == 0 || !n.agyIdle.TryAcquireSlot() {
		return refuse("the account or session is cooling down, already compacted or busy")
	}
	run, ok := n.beginAgyIdle(h, row, match, now)
	if !ok {
		n.agyIdle.ReleaseSlot()
		return refuse("compaction quota is unavailable")
	}
	finish := func(err error) error {
		defer n.agyIdle.ReleaseSlot()
		n.settleAgyIdle(run, err, "pre-input")
		return err
	}
	if explicit {
		current, ok := h.row(id)
		if !ok || !live() || !n.eligibleAgyCompact(h, current) || current.Rev != row.Rev {
			return "", finish(agyCompactFailed(ctx, "the session changed during admission"))
		}
	}
	compaction, err := n.startRuntimeCompactionLocked(ctx, h, id, limits.Assistant(), true, explicit)
	if err != nil {
		_ = finish(err)
	} else {
		checkpoint := compaction.checkpoint
		if explicit {
			checkpoint = nil
		}
		n.logger.Printf("agy %s: pre-input compaction with %d tokens (explicit=%t, warm=%t)", id, row.ContextTokens, explicit, match.Warm())
		err = agy.AwaitIdleInput(ctx, compaction.done, checkpoint, func() error { return finish(compaction.result()) })
	}
	switch {
	case !explicit:
		return "", err
	case err != nil:
		return refuse(err.Error())
	case !live() || n.segmentHasInteraction(id):
		return refuse("the session changed during compaction")
	}
	return compaction.generation, nil
}

func (n *Node) agyNow() time.Time { return n.agyIdle.Now() }

func (n *Node) setAgyIdleCompaction(p assistantwire.AgyIdleCompaction) {
	n.agyIdlePolicy.Set(n.dir, p)
}

func (n *Node) agyIdleCompactionPolicy() assistantwire.AgyIdleCompaction {
	return n.agyIdlePolicy.Current(n.dir)
}

func (n *Node) setPendingInteractionSessions(ids []string) {
	if len(ids) == 0 {
		n.pendingIxSessions.Store(nil)
		return
	}
	next := make(map[string]bool, len(ids))
	for _, id := range ids {
		if id != "" {
			next[id] = true
		}
	}
	if len(next) == 0 {
		n.pendingIxSessions.Store(nil)
		return
	}
	n.pendingIxSessions.Store(&next)
}

func (n *Node) hasPendingInteraction(id string) bool {
	if id == "" {
		return false
	}
	m := n.pendingIxSessions.Load()
	return m != nil && (*m)[id]
}

func agyIdleQuotaScope(h *runtimeConn, row proto.Session) string {
	return agy.IdleQuotaScope(row.Launcher, h.helloLauncher(), h.id(), agyAgent, proto.RuntimeQuotaScope)
}

func agyCompactFailed(ctx context.Context, detail string) error {
	return refusal(proto.CodeCompactFailed, i18n.T(i18n.From(ctx), "assistant-start.compact_if_full_failed", i18n.Args{"detail": detail}), nil)
}
