package logicalrow

import (
	"cmp"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	authLive          uint8 = 1 << iota // non-placeholder, non-offline row
	authExactPrimary                    // row's machine_id equals primaryHost directly
	authManaged                         // backed by a non-deleted logical_conversations root on this machine
	authPrimaryHost                     // machine or its logical active segment resolves to primaryHost
	authExactExplicit                   // machine equals explicit owner directly
	authExplicit                        // machine is physically equivalent to explicit owner
)

// authorityStaticMask excludes authLive so static ownership/host authority forms a strict
// partial order across machines that cannot cycle or vary with transient offline states.
const authorityStaticMask = authExplicit | authExactExplicit | authPrimaryHost | authManaged | authExactPrimary

func logicalInfo(logical []db.LogicalConversation, machine, sid, primaryHost string, sameMachine func(string, string) bool) (managed, activeOnPrimary bool) {
	if machine == "" || sid == "" {
		return false, false
	}
	for i := range logical {
		c := &logical[i]
		if c.Deleted || c.MachineID != machine || c.SessionID != sid {
			continue
		}
		managed = true
		if primaryHost != "" {
			if a, ok := c.Active(); ok && sameMachine(a.MachineID, primaryHost) {
				activeOnPrimary = true
			}
		}
		return managed, activeOnPrimary
	}
	return false, false
}

func authorityBits(machine, sid string, live bool, primaryHost string, explicitOwner func(string) string, sameMachine func(string, string) bool, logical []db.LogicalConversation) uint8 {
	var bits uint8
	if sameMachine == nil {
		sameMachine = func(a, b string) bool { return a != "" && a == b }
	}
	if explicitOwner != nil && sid != "" {
		if owner := explicitOwner(sid); owner != "" {
			if sameMachine(machine, owner) {
				bits |= authExplicit
			}
			if machine == owner {
				bits |= authExactExplicit
			}
		}
	}
	managed, activeOnPrimary := logicalInfo(logical, machine, sid, primaryHost, sameMachine)
	if managed {
		bits |= authManaged
	}
	if primaryHost != "" && (sameMachine(machine, primaryHost) || activeOnPrimary) {
		bits |= authPrimaryHost
	}
	if primaryHost != "" && machine == primaryHost {
		bits |= authExactPrimary
	}
	if live {
		bits |= authLive
	}
	return bits
}

func sessionLive(s proto.Session) bool {
	return !s.LogicalPlaceholder && s.Status != proto.StatusOffline && s.State != proto.StateOffline
}

// PreferConversation reports whether cand is more authoritative than prev when both rows
// project the same assistant session_id across different machines.
func PreferConversation(cand, prev proto.Session, primaryHost string, explicitOwner func(string) string, sameMachine func(string, string) bool, logical []db.LogicalConversation) bool {
	// A real node row keeps its Cwd, LastText, Tags and writable identity even when a manager placeholder's DB
	// activity timestamp is newer. Placeholders only stand in where no physical row is listed.
	cm, pm := cmp.Or(cand.MachineID, primaryHost), cmp.Or(prev.MachineID, primaryHost)
	cb := authorityBits(cm, cand.SessionID, sessionLive(cand), primaryHost, explicitOwner, sameMachine, logical)
	pb := authorityBits(pm, prev.SessionID, sessionLive(prev), primaryHost, explicitOwner, sameMachine, logical)
	if cb != pb {
		return cb > pb
	}
	if cand.LogicalPlaceholder != prev.LogicalPlaceholder {
		return !cand.LogicalPlaceholder
	}
	if !cand.UpdatedAt.Equal(prev.UpdatedAt) {
		return cand.UpdatedAt.After(prev.UpdatedAt)
	}
	return cm < pm
}

// DedupeConversations collapses cross-machine duplicate projections of the same assistant
// session_id, retaining the most authoritative row per session_id while preserving order.
func DedupeConversations(rows []proto.Session, primaryHost string, explicitOwner func(string) string, sameMachine func(string, string) bool, logical []db.LogicalConversation) []proto.Session {
	if len(rows) < 2 {
		return rows
	}
	out := make([]proto.Session, 0, len(rows))
	pos := make(map[string]int, len(rows))
	// A switched logical conversation's retired or active physical segments are sources behind one root row, not
	// separate conversations to reveal in the list.
	nonRootPhysical := map[[2]string]bool{}
	for _, c := range logical {
		for _, segment := range c.Segments {
			if segment.MachineID != "" && (segment.MachineID != c.MachineID || segment.SessionID != c.SessionID) {
				nonRootPhysical[[2]string{segment.MachineID, segment.SessionID}] = true
			}
		}
	}
	for _, row := range rows {
		if row.SessionID == "" {
			out = append(out, row)
			continue
		}
		if nonRootPhysical[[2]string{row.MachineID, row.SessionID}] {
			continue
		}
		if idx, exists := pos[row.SessionID]; exists {
			if PreferConversation(row, out[idx], primaryHost, explicitOwner, sameMachine, logical) {
				out[idx] = row
			}
			continue
		}
		pos[row.SessionID] = len(out)
		out = append(out, row)
	}
	return out
}

// IsShadowedAssistant reports whether (machine, sid) is a non-authoritative cross-machine copy
// superseded by another non-equivalent machine that strictly dominates its static ownership or
// host authority (explicit owner, logical conversation on primary host, or primary host listing).
//
// Only a copy that exists can shadow another: the explicit owner and the primary host count only
// while they carry sid, by listing it (lists) or holding a non-deleted logical root for it. A record
// naming a machine that no longer carries the conversation (a direction recorded under a former
// hub's machine id, kept across a migration without machine_aliases) must never hide the only
// real copy: a hidden row leaves the apps without the conversation at all, a duplicate does not.
func IsShadowedAssistant(machine, sid string, primaryHost string, explicitOwner func(string) string, sameMachine func(string, string) bool, logical []db.LogicalConversation, lists func(machine, sid string) bool) bool {
	if machine == "" || sid == "" {
		return false
	}
	if sameMachine == nil {
		sameMachine = func(a, b string) bool { return a != "" && a == b }
	}
	carries := func(peer string) bool {
		if lists != nil && lists(peer, sid) {
			return true
		}
		for i := range logical {
			if c := &logical[i]; !c.Deleted && c.SessionID == sid && sameMachine(peer, c.MachineID) {
				return true
			}
		}
		return false
	}
	selfStatic := authorityBits(machine, sid, false, primaryHost, explicitOwner, sameMachine, logical) & authorityStaticMask
	if explicitOwner != nil {
		if owner := explicitOwner(sid); owner != "" && !sameMachine(machine, owner) && carries(owner) {
			peerStatic := authorityBits(owner, sid, false, primaryHost, explicitOwner, sameMachine, logical) & authorityStaticMask
			if peerStatic > selfStatic {
				return true
			}
		}
	}
	for i := range logical {
		c := &logical[i]
		if c.Deleted || c.SessionID != sid || sameMachine(machine, c.MachineID) {
			continue
		}
		peerStatic := authorityBits(c.MachineID, sid, false, primaryHost, explicitOwner, sameMachine, logical) & authorityStaticMask
		if peerStatic > selfStatic {
			return true
		}
	}
	if primaryHost != "" && !sameMachine(machine, primaryHost) && lists != nil && lists(primaryHost, sid) {
		peerStatic := authorityBits(primaryHost, sid, false, primaryHost, explicitOwner, sameMachine, logical) & authorityStaticMask
		if peerStatic > selfStatic {
			return true
		}
	}
	return false
}

// ShadowedAssistantKeys returns the (machine, session_id) keys of assistant rows in rows that
// are shadowed by a strictly more authoritative projection on another machine.
func ShadowedAssistantKeys(machine string, rows []proto.Session, primaryHost string, explicitOwner func(string) string, sameMachine func(string, string) bool, logical []db.LogicalConversation, lists func(machine, sid string) bool) map[[2]string]bool {
	var hidden map[[2]string]bool
	for i := range rows {
		if !rows[i].Assistant || rows[i].SessionID == "" {
			continue
		}
		if IsShadowedAssistant(machine, rows[i].SessionID, primaryHost, explicitOwner, sameMachine, logical, lists) {
			if hidden == nil {
				hidden = map[[2]string]bool{}
			}
			hidden[[2]string{machine, rows[i].SessionID}] = true
		}
	}
	return hidden
}

// CloneHiddenKeys returns a shallow mutable copy of src, or nil when src is empty.
func CloneHiddenKeys(src map[[2]string]bool) map[[2]string]bool {
	if len(src) == 0 {
		return nil
	}
	out := make(map[[2]string]bool, len(src))
	for k := range src {
		out[k] = true
	}
	return out
}

// MergeHiddenKeys merges src into dst, allocating dst only when src is non-empty.
func MergeHiddenKeys(dst, src map[[2]string]bool) map[[2]string]bool {
	if len(src) == 0 {
		return dst
	}
	if dst == nil {
		return src
	}
	for k := range src {
		dst[k] = true
	}
	return dst
}

// ExplicitOwner returns the explicitly configured machine for sid when sid is the
// main conversation, the background supervisor, or a conversation-backed direction.
func ExplicitOwner(sid, mainID, mainMachine, bgID, bgMachine, primaryHost, dirMachine string) string {
	switch {
	case sid == "":
		return ""
	case mainID != "" && sid == mainID:
		return mainMachine
	case bgID != "" && sid == bgID:
		return cmp.Or(bgMachine, primaryHost)
	default:
		return dirMachine
	}
}
