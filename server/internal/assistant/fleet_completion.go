package assistant

import (
	"github.com/nwverse/persona/server/internal/assistant/donealert"
	"github.com/nwverse/persona/server/internal/proto"
)

// Codex children are separate sessions, unlike Claude's embedded Subagents.
// Follow public, machine-scoped IDs, including nested children and missing
// intermediate parents whose source supplied the root. Raw thread IDs are not
// enough to join sessions: two Codex homes can contain the same raw ID.
func (s *Service) completionChildrenRunning(machine string, root proto.Session) bool {
	if donealert.CompletionChild(root) {
		return false
	}
	// Only the running children are copied out of the machine's list; of each row only its parent is kept, the last
	// row of an id counting (a parent no row names is "", as is one whose row has none).
	parentOf := map[string]string{}
	running, _ := s.nodeSessionsWhere(machine, func(sess *proto.Session) bool {
		if sess.ParentSessionID != "" {
			parentOf[sess.SessionID] = sess.ParentSessionID
		} else {
			delete(parentOf, sess.SessionID)
		}
		return sess.SessionID != root.SessionID && donealert.CompletionChild(*sess) &&
			(sess.Status == proto.StatusWorking || sess.Status == proto.StatusBlocked || backgroundRunning(*sess))
	})
	for _, child := range running {
		if child.RootSessionID == root.SessionID {
			return true
		}
		seen := map[string]bool{child.SessionID: true}
		for parent := child.ParentSessionID; parent != "" && !seen[parent]; parent = parentOf[parent] {
			if parent == root.SessionID {
				return true
			}
			seen[parent] = true
		}
	}
	return false
}

func (s *Service) finishedDuplicate(machine string, sess proto.Session) bool {
	return s.fleet.stopSigs.FinishedDuplicate(machine, sess)
}

func (s *Service) stopDuplicate(machine, sid string) bool {
	return s.fleet.stopSigs.StopDuplicate(machine, sid)
}
