package node

import (
	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The native SQLite queue read layer stays node-owned: it reads the machine's
// queue_*.sqlite through the node query seam and cache. The withdrawal
// orchestration over those reads lives in codexdesktop.Driver; the Node methods
// below are thin delegations so every white-box caller keeps its surface.

var codexNativeQueueCache codexqueue.NativeCache

// codexNativeQueueQuery is indirected so tests can verify cache hits without spawning sqlite3.
var codexNativeQueueQuery = querySQLite

// codexNativeQueue reads per-thread queued display texts from queue_*.sqlite, cached by DB+WAL stamp.
func codexNativeQueue(home string) (map[string][]string, error) {
	return codexNativeQueueIn(home, nil)
}

func codexNativeQueueIn(home string, pass *codexListPass) (map[string][]string, error) {
	texts, _, _, err := codexNativeQueueItemsIn(home, pass)
	return texts, err
}

func codexNativeQueueItems(home string) (texts map[string][]string, clientIDs map[string][]string, hasDB bool, err error) {
	return codexNativeQueueItemsIn(home, nil)
}

func codexNativeQueueItemsIn(home string, pass *codexListPass) (texts map[string][]string, clientIDs map[string][]string, hasDB bool, err error) {
	var db string
	if pass != nil {
		if names, err := pass.dirNames(home); err == nil {
			db = codexqueue.PickLatestCodexQueueDB(home, names)
		}
	} else {
		db = codexqueue.LatestDB(home)
	}
	return codexNativeQueueCache.ReadDB(home, db, codexAppDBRefresh, func(db string) string {
		return db + ";" + fileStamp(db) + fileStamp(db+"-wal") + codexSQLiteStamp()
	}, codexNativeQueueQuery)
}

func (n *Node) codexSessionIDFor(home, threadID string) string {
	return n.cdxDriver().CodexSessionIDFor(home, threadID)
}

func (n *Node) noteCodexQueued(sessionID, home, threadID, clientID string, source int) {
	n.cdxDriver().NoteCodexQueued(sessionID, home, threadID, clientID, source)
}

func (n *Node) markCodexQueuedConsumed(sessionID, clientID string) {
	n.cdxDriver().MarkCodexQueuedConsumed(sessionID, clientID)
}

func (n *Node) markCodexQueuedWithdrawn(sessionID, clientID string) bool {
	return n.cdxDriver().MarkCodexQueuedWithdrawn(sessionID, clientID)
}

func (n *Node) observeCodexQueueSnapshot(sessionID, home, threadID string, clientIDs []string, source int, authoritative bool) {
	n.cdxDriver().ObserveCodexQueueSnapshot(sessionID, home, threadID, clientIDs, source, authoritative)
}

func (n *Node) withdrawnQueuedIDs(sessionID string) []wireids.ClientMsgID {
	return n.cdxDriver().WithdrawnQueuedIDs(sessionID)
}
