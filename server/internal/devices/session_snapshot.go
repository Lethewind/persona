package devices

import (
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type sessionSnapshot struct {
	peer     *rpc.Peer
	revision uint64
	seq      uint64
}

func (m *Machine) beginSessionSnapshot(peer *rpc.Peer) *sessionSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.beginSessionSnapshotLocked(peer)
}

// beginSessionSnapshotLocked starts one list attempt in request order. m.mu is held.
func (m *Machine) beginSessionSnapshotLocked(peer *rpc.Peer) *sessionSnapshot {
	m.sessionListSeq++
	return &sessionSnapshot{peer: peer, revision: m.sessionRevision, seq: m.sessionListSeq}
}

func (m *Machine) sessionsRevision() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.sessionRevision
}

// installSessionsSnapshot applies request sequencing separately from sessions.changed revision fencing.
// Its second result asks the caller to forward the current list left unforwarded by a newer response.
func (m *Machine) installSessionsSnapshot(snapshot *sessionSnapshot, list []proto.Session, complete, forward bool) (bool, bool) {
	m.mu.Lock()
	if m.peer != snapshot.peer {
		m.mu.Unlock()
		return false, false
	}
	if m.sessionRevision != snapshot.revision {
		// An event can arrive before any successful list response. Whichever
		// caller opens the initial gate must publish that event once, even
		// if the caller itself only wanted to observe the list. A forwarding
		// caller can also drain a newer probe's unpublished list once.
		first := !m.initialListDone
		m.initialListDone = true
		forwardCurrent := (first || (forward && m.sessionsUnforwarded)) && m.currentConnectionListCompleteLocked(time.Now())
		if forwardCurrent {
			m.sessionsUnforwarded = false
		}
		m.mu.Unlock()
		return false, forwardCurrent
	}
	if snapshot.seq != 0 && snapshot.seq <= m.appliedListSeq {
		m.initialListDone = true
		forwardCurrent := forward && m.sessionsUnforwarded
		if forwardCurrent {
			m.sessionsUnforwarded = false
		}
		m.mu.Unlock()
		return false, forwardCurrent
	}
	if snapshot.seq != 0 {
		m.appliedListSeq = snapshot.seq
	}
	m.sessionsUnforwarded = !forward
	m.takeRows(list)
	_, fences := m.reconcileRouteLeasesLocked(list)
	m.sessions = list
	m.sessionsListed = true
	m.initialListDone = true
	m.sessionsComplete = complete
	m.lastSeen = time.Now().UTC()
	m.mu.Unlock()
	m.lanes.observeSessions(list)
	m.sendRouteFences(fences)
	return true, false
}

// acceptSessionsListWithCompleteness installs and optionally forwards a response only while its attempt still owns the current list.
// A stale forwarding response can publish a newer accepted list that a non-forwarding caller left unpublished.
// It always returns the current accepted list so a caller can make its own decision without using rejected rows.
// sessionsEventMu makes accepting the response, reading the current list, and forwarding it one ordering unit.
func (m *Machine) acceptSessionsListWithCompleteness(snapshot *sessionSnapshot, list []proto.Session, complete, forward bool) ([]proto.Session, bool) {
	m.sessionsEventMu.Lock()
	defer m.sessionsEventMu.Unlock()
	accepted, forwardCurrent := m.installSessionsSnapshot(snapshot, list, complete, forward)
	if !accepted {
		sessions, currentComplete := m.sessionListSnapshot(time.Now())
		if forwardCurrent {
			m.d.forward(m.cfg.ID, "sessions.changed", sessionEventPayload(sessions, currentComplete))
		}
		return sessions, false
	}
	m.d.heldWake(m.cfg.ID)      // a message held for a session listed now goes (held.go)
	m.d.heldStartWake(m.cfg.ID) // held new-Agent starts for this computer go now (held_starts.go)
	sessions := m.sessionList()
	if forward {
		m.d.forward(m.cfg.ID, "sessions.changed", sessionEventPayload(sessions, complete))
	}
	return sessions, true
}

func sessionEventPayload(list []proto.Session, complete bool) map[string]any {
	payload := map[string]any{"sessions": list}
	if !complete {
		payload["incomplete"] = true
	}
	return payload
}
