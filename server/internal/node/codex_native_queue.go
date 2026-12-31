package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/appdb"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhistory"
	"github.com/nwverse/persona/server/internal/node/transcriptindex"

	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The queue the Codex App keeps in queue_*.sqlite, and the messages of ours that left a Codex queue without running.

var codexNativeQueueCache codexqueue.NativeCache

// codexNativeQueueItemsIn is what waits in the queue of home for each thread, its texts and our message ids, cached by the
// DB and WAL stamps.
func codexNativeQueueItemsIn(home string, pass *listFS) (texts map[string][]string, clientIDs map[string][]string, hasDB bool, err error) {
	var db string
	if pass != nil {
		if names, err := pass.dirNames(home); err == nil {
			db = codexqueue.PickLatestCodexQueueDB(home, names)
		}
	} else {
		db = codexqueue.LatestDB(home)
	}
	return codexNativeQueueCache.ReadDB(home, db, appdb.Refresh, func(db string) string {
		return db + ";" + fileStamp(db) + fileStamp(db+"-wal") + codexhistory.SQLiteStamp()
	}, querySQLite)
}

// codexSessionIDFor is the session of thread in home, by its registered source first.
func (n *Node) codexSessionIDFor(home, threadID string) string {
	if threadID == "" || n.codices == nil {
		return threadID
	}
	n.codices.mu.Lock()
	defer n.codices.mu.Unlock()
	for id, src := range n.codices.threads {
		if src.thread == threadID && (home == "" || src.home == home) {
			return id
		}
	}
	if home != "" {
		return codexSourceID(home, threadID, n.codices.config.LegacyHome)
	}
	return threadID
}

func (n *Node) noteCodexQueued(sessionID, home, threadID, clientID string, source int) {
	n.codexWithdrawals.NoteQueued(sessionID, home, threadID, clientID, source, time.Now())
}

// markCodexQueuedConsumed notes that Send now put a queued message into the running turn. The echo record keeps it, so a
// restarted node does not take the message for a withdrawn one.
func (n *Node) markCodexQueuedConsumed(sessionID, clientID string) {
	if sessionID == "" || clientID == "" {
		return
	}
	now := time.Now()
	n.codexWithdrawals.MarkConsumed(sessionID, clientID, now)
	if rec, changed, matchedLine := n.echoes.MarkQueuedStatus(sessionID, clientID, true, now); changed && !matchedLine {
		n.notifyEcho(rec)
		n.notifySessionsSoon()
	}
}

// markCodexQueuedWithdrawn notes that a queued message left the queue without running, unless the transcript has it. A
// late departure check passes commit, which claims its own token: a claim that fails marks nothing and tells nobody.
// The user's own edit passes nil.
func (n *Node) markCodexQueuedWithdrawn(sessionID, clientID string, commit func(time.Time) bool) bool {
	if sessionID == "" || clientID == "" {
		return false
	}
	now := time.Now()
	if commit != nil {
		if n.echoes.MatchedLine(sessionID, clientID) {
			n.codexWithdrawals.DropTracking(sessionID, clientID)
			return false
		}
		if !commit(now) {
			return false
		}
	}
	rec, marked, matchedLine := n.echoes.MarkQueuedStatus(sessionID, clientID, false, now)
	if matchedLine {
		n.codexWithdrawals.DropTracking(sessionID, clientID)
		return false
	}
	if marked {
		n.notifyEcho(rec)
	}
	changed := commit != nil || n.codexWithdrawals.MarkWithdrawn(sessionID, clientID, now) || marked
	if changed {
		n.notifySessionsSoon()
	}
	return changed
}

// codexWithdrawLooks is when the transcript is looked at again after a queued message left the queue, before it counts
// as withdrawn (#32509).
var codexWithdrawLooks = []time.Duration{400 * time.Millisecond, 1200 * time.Millisecond}

func (n *Node) observeCodexQueueSnapshot(sessionID, home, threadID string, clientIDs []string, source int, authoritative bool) {
	if sessionID == "" {
		return
	}
	for _, gone := range n.codexWithdrawals.ObserveSnapshot(sessionID, home, threadID, clientIDs, source, authoritative, time.Now(), transcriptindex.EchoWithin, n.echoes.HasExpected) {
		go n.codexWithdrawals.VerifyDeparture(gone, codexWithdrawLooks, n.codexQueuedInTranscript, n.codexStillQueued, n.echoes.MatchedLine,
			func(sessionID, clientID string, commit func(time.Time) bool) {
				n.markCodexQueuedWithdrawn(sessionID, clientID, commit)
			})
	}
}

func (n *Node) codexQueuedInTranscript(sessionID, clientID string) (inTranscript, alreadyWithdrawn, readable bool) {
	noted := func() (seen, withdrawn bool) {
		rec, ok := n.echoes.Record(sessionID, clientID)
		seen = ok && (rec.Line != "" || !rec.Consumed.IsZero())
		return seen, ok && !seen && !rec.Withdrawn.IsZero()
	}
	if seen, withdrawn := noted(); seen || withdrawn {
		return seen, withdrawn, true
	}
	f, err := n.file(sessionID)
	if err != nil || n.refresh(sessionID, f) != nil {
		return false, false, false
	}
	n.echoed(sessionID, f, nil)
	if seen, withdrawn := noted(); seen || withdrawn {
		return seen, withdrawn, true
	}
	items, _ := f.LoadedItems()
	return slices.ContainsFunc(items, func(it proto.Item) bool {
		return it.ClientMsgID != "" && strings.EqualFold(it.ClientMsgID, clientID)
	}), false, true
}

func (n *Node) codexStillQueued(gone codexqueue.Candidate) (inQueue, readable bool) {
	if gone.Source() == codexqueue.SourceWire {
		if c, t, err := n.codexOwner(gone.SessionID()); err == nil && c.wire != nil && t.id != "" {
			_, clientIDs, _, err := codexqueue.NewThread(c.wire.Call, t.id).Snapshot(c.ctx)
			return err == nil && codexqueue.ContainsClientID(clientIDs, gone.ClientMsgID()), err == nil
		}
	}
	if gone.Home() == "" || gone.ThreadID() == "" {
		return false, false
	}
	_, clientIDs, hasDB, err := codexNativeQueueItemsIn(gone.Home(), nil)
	if err != nil || !hasDB {
		return false, false
	}
	return codexqueue.ContainsClientID(clientIDs[gone.ThreadID()], gone.ClientMsgID()), true
}

func (n *Node) withdrawnQueuedIDs(sessionID string) []wireids.ClientMsgID {
	if sessionID == "" {
		return nil
	}
	const keep = 20 * time.Minute
	now := time.Now()
	return n.codexWithdrawals.MergeWithdrawn(sessionID, n.echoes.WithdrawnQueuedMap(sessionID, now, keep), n.echoes.MatchedLine, now)
}
