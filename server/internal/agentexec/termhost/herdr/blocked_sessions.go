// Persistence codec, bounded trim and the configurable-session filter for the
// blocked named-herdr-session feature (#14898). These are the field-free,
// node-state-free halves of the node's herdrsessions.go: the Node keeps the
// blocked list/id map, its mutex and the file IO; this core owns the on-disk
// shape, the 2000-id bound and the list filtering/sorting.

package herdr

import (
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
)

// BlockedSessionsFile is the node data file holding the blocked list.
const BlockedSessionsFile = "herdr-sessions-blocked.json"

// MaxBlockedIDs bounds remembered session-id -> named-session mappings.
const MaxBlockedIDs = 2000

// blockedSessionsDisk is the on-disk shape. The exported BlockedSessionsDisk
// alias exposes it to the node adapter without adding a counted exported record.
type blockedSessionsDisk struct {
	Blocked  []string          `json:"blocked"`
	Sessions map[string]string `json:"sessions,omitempty"`
}

// BlockedSessionsDisk is the node's persisted blocked-session record (alias).
type BlockedSessionsDisk = blockedSessionsDisk

// TrimBlockedIDs drops mappings until len(m) <= MaxBlockedIDs. The map is
// mutated in place; the caller holds the node mutex.
func TrimBlockedIDs(m map[string]string) {
	if len(m) <= MaxBlockedIDs {
		return
	}
	for k := range m {
		delete(m, k)
		if len(m) <= MaxBlockedIDs {
			return
		}
	}
}

// CleanBlockedDisk normalizes a decoded disk record into the clean blocked
// names and the clean id -> session mappings.
func CleanBlockedDisk(disk BlockedSessionsDisk) (blocked []string, ids map[string]string) {
	blocked = proto.CleanBlockedHerdrSessions(disk.Blocked)
	if len(disk.Sessions) > 0 {
		ids = make(map[string]string, len(disk.Sessions))
		for sid, sess := range disk.Sessions {
			if name, ok := proto.CleanHerdrSessionName(sess); ok && sid != "" {
				ids[sid] = name
			}
		}
	}
	return blocked, ids
}

// namedSessionInfo is the subset of the classic client's session info the list
// filter needs, supplied by the node adapter.
type namedSessionInfo struct {
	Name    string
	Default bool
	Running bool
}

// NamedSessionInfo is the node-supplied session info view (alias).
type NamedSessionInfo = namedSessionInfo

// namedSession is one configurable named session for the RPC reply.
type namedSession struct {
	Name    string `json:"name"`
	Running bool   `json:"running"`
}

// NamedSession is the filtered list item (alias).
type NamedSession = namedSession

// FilterNamedSessions keeps configurable, non-default, non-Persona-own named
// sessions and sorts them by name. isOwn reports persona-* data-directory
// sessions.
func FilterNamedSessions(infos []NamedSessionInfo, isOwn func(string) bool) []NamedSession {
	out := make([]NamedSession, 0, len(infos))
	for _, info := range infos {
		if info.Default || isOwn(info.Name) {
			continue
		}
		name, ok := proto.CleanHerdrSessionName(info.Name)
		if !ok {
			continue
		}
		out = append(out, NamedSession{Name: name, Running: info.Running})
	}
	slices.SortFunc(out, func(a, b NamedSession) int {
		if a.Name < b.Name {
			return -1
		}
		if a.Name > b.Name {
			return 1
		}
		return 0
	})
	return out
}
