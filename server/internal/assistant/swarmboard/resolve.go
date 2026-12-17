package swarmboard

import (
	"cmp"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// FindLogical locates a logical conversation row by public session ID.
func FindLogical(rows []db.LogicalConversation, sid string) (machine string, found, deleted bool) {
	for i := range rows {
		if rows[i].SessionID == sid {
			return rows[i].MachineID, true, rows[i].Deleted
		}
	}
	return "", false, false
}

// CollectSessions scans items and partitions matching sessions into assistant rows versus non-assistant rows.
func CollectSessions[T any](
	items []T,
	lookup func(item T) (mid string, sess proto.Session, isAssistant, ok bool),
	isAssistantRow func(proto.Session) bool,
	strict bool,
) (found []proto.Session, nonAssistant bool) {
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		mid, sess, isAsst, ok := lookup(item)
		if !ok || mid == "" || seen[mid] {
			continue
		}
		seen[mid] = true
		if isAsst || (strict && isAssistantRow != nil && isAssistantRow(sess)) {
			sess.MachineID = mid
			found = append(found, sess)
		} else {
			nonAssistant = true
		}
	}
	return found, nonAssistant
}

// ResolveMode selects how ResolveMachine resolves a conversation's hosting computer.
const (
	ResolveDefault   = 0
	ResolveDirection = 1
	ResolveStrict    = 2
)

// ResolveMachine resolves the computer hosting conversation sid according to mode:
//   - ResolveDefault: mirrors Service.conversationMachineWithSettings (falls back to defaultM).
//   - ResolveDirection: mirrors Service.directionMachine (checks supervisor and direction before sessions).
//   - ResolveStrict: resolves known assistant conversations only, refuses non-assistant rows, and never falls back.
func ResolveMachine(
	sid string,
	mode int,
	mainID, mainM, supID, supM, defaultM string,
	findSessions func(strict bool) (assistant []proto.Session, nonAssistant bool),
	dedupe func([]proto.Session) []proto.Session,
	logical func() (machine string, found, deleted bool),
	directionM, originM, titleM func() string,
	hasDevice func(string) bool,
) (string, bool, error) {
	if sid == "" {
		if mode == ResolveStrict {
			return "", false, nil
		}
		return defaultM, false, nil
	}
	if mainID != "" && mainID == sid {
		return mainM, mainM != "", nil
	}
	if mode != ResolveDefault && supID != "" && supID == sid {
		m := cmp.Or(supM, defaultM)
		return m, m != "", nil
	}
	if mode == ResolveDirection && directionM != nil {
		if m := directionM(); m != "" {
			return m, true, nil
		}
	}
	if findSessions != nil {
		found, nonAssistant := findSessions(mode == ResolveStrict)
		if len(found) > 0 {
			if best := dedupe(found); len(best) > 0 {
				return best[0].MachineID, true, nil
			}
		}
		if mode == ResolveStrict && nonAssistant {
			return "", false, nil
		}
	}
	if mode == ResolveStrict && logical != nil {
		if m, ok, deleted := logical(); ok {
			if deleted {
				return "", false, db.ErrConversationDeleted
			}
			return m, m != "", nil
		}
	}
	if directionM != nil {
		if m := directionM(); m != "" {
			return m, true, nil
		}
	}
	for _, fn := range []func() string{originM, titleM} {
		if fn == nil {
			continue
		}
		if m := fn(); m != "" && (mode == ResolveStrict || hasDevice == nil || hasDevice(m)) {
			return m, true, nil
		}
	}
	if mode == ResolveStrict {
		return "", false, nil
	}
	return defaultM, false, nil
}
