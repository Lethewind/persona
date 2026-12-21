package node

import (
	"time"

	"github.com/nwverse/persona/server/internal/agentexec/claude/desktop"
)

// The unread/attendance core — the file-backed SeenStore, the macOS attendance
// parsers and the platform attendance probe — lives in
// agentexec/claude/desktop. This file keeps the node call sites and the
// Node method; the node still owns the state directory (n.dir) and the
// test-overridable attendance probe.

// desktopSeenStore is the process-local, file-backed seen-attended book.
type desktopSeenStore = desktop.SeenStore

// claudeAppAttended is the attendance probe. A variable so tests set it; the
// default is the platform probe in the desktop package.
var claudeAppAttended = desktop.AttendedNow

// desktopTurnUnread reports whether the last turn of desktop session id, which
// rests now, ended while nobody saw it. Someone attending it now sees it: that
// is kept, and it is not unread. The decision and the seen record live in the
// desktop package's SeenStore.
func (n *Node) desktopTurnUnread(id string, x claudeDesktopIndex) bool {
	return n.desktopSeen.TurnUnread(n.dir, id, x, claudeAppAttended, func() int64 { return time.Now().UnixMilli() })
}
