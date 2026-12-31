// Package record owns what a node remembers of its sessions: the stored records, the locks and the order they are
// written in, and the rules that say what one record keeps of another. A record is a row of eleven field groups, each
// changed by its own file only; code outside the package changes one through an operation of Store that names what
// happened, and reads one as a View. It depends only on shared contracts, the pane book and the standard library, so
// the execution domains can use it without reaching into ordinary node domains.
//
//persona:layer library
package record

import (
	"crypto/rand"
	"fmt"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Store remembers which sessions Persona started and with which launcher. It lives in the hub's Postgres:
// loaded with `state.load` when the node starts and written through with `state.put` events. A session with a record
// is Persona's (takesReport, close and decorateIn's StartedByPersona go by that): what the node only observes of the
// user's own sessions never goes in (agentexec/claude/ultracode keeps that in memory, #5510).
type Store struct {
	// persistMu orders each snapshot and rows mutation with its persist callback. Acquire it before mu and release
	// it only after persist returns; neither n.mu nor mu is held across persist. Node recovery/ultracode writers take
	// their own lock (nodeassistant.Owner.RecordMark, the ultracode state's persistMu) before this one (releasing n.mu after their own
	// snapshots),
	// and switchflow.Book.drain releases the book's lock before AdoptSwitch takes it.
	persistMu             sync.Mutex
	mu                    sync.Mutex
	visitorNotes          sync.Mutex // NoteVisitorProcesses alone, before the others
	rows                  map[string]row
	olderStarts           map[string]bool
	startAliases          map[string]string
	provisionalGuestRooms GuestRoomClaims
	revokedGuests         map[string]revokedGuest
	revokedGuestRooms     map[string]revokedGuest
	// guestRooms indexes rows by non-empty guest room (room id -> session id) for HasGuestRoomID, which the session
	// list and the runtime host's events ask once per session: a scan of every record per call made those O(records x
	// sessions) under mu (#31687). Built by the first lookup; storeLocked and dropLocked set it to nil (rebuild) when a
	// write changes or removes a record's room, which only meeting rooms have.
	guestRooms      map[string]string
	pendingTaint    PendingTaintBook
	pendingBoundary PendingBoundaryBook
	persist         func(id string, v Saved)
	onDelete        func(id string)
	// loading: the hub's copy has yet to come (Serve opens it before loadState runs, which closes it). Until then a
	// session without a record may still be Persona's. Nil once loaded.
	loading chan struct{}
	// observed says an id names what the node found by itself, a waiting Codex or a Cursor pane: a record of one is
	// Persona's only once it names a launcher.
	observed func(id string) bool
	// waiting says an id stands for a Codex whose thread is not known yet, which no start of the past can have been.
	waiting func(id string) bool
}

// New is an empty store. waiting and observed classify session ids (Store).
func New(waiting, observed func(id string) bool) *Store {
	return &Store{rows: map[string]row{}, waiting: waiting, observed: observed}
}

// Saved is one session's record on its way to the hub, or, when a connection could not send it, to the next
// connection's store. Only a store makes one, and only for the session it was read of.
type Saved struct {
	session string
	saved   row
}

// ID is the session the record is of.
func (v Saved) ID() string { return v.session }

// MarshalJSON is the record as the hub stores it.
func (v Saved) MarshalJSON() ([]byte, error) { return v.saved.MarshalJSON() }

// NamesCreation says the record carries a creation receipt of a shared session.
func (v Saved) NamesCreation() bool {
	return v.saved.launch.creationID != "" || v.saved.launch.incarnation != ""
}

// LastLeg is the session the conversation ran in before, "" for a conversation that switched no engine.
func (v Saved) LastLeg() string {
	if k := len(v.saved.model.engineHistory); k > 0 {
		return v.saved.model.engineHistory[k-1].SessionID
	}
	return ""
}

// readRow returns the stored value without copying what it points to.
func (s *Store) readRow(id string) (row, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.rows[id]
	return v, ok
}

// update changes session id's record with change under the lock and writes it through when change says it changed;
// false when the session has no record: nothing is written for it.
func (s *Store) update(id string, change func(v *row) bool) bool {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	return s.changePersistLocked(id, nil, change)
}

// updateOrCreate is update for a session that may have no record: change then starts from initial.
func (s *Store) updateOrCreate(id string, initial row, change func(v *row) bool) {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	s.changePersistLocked(id, &initial, change)
}

func (s *Store) changePersistLocked(id string, initial *row, change func(v *row) bool) bool {
	send, exists := s.updateRecordLocked(id, initial, change)
	if send != nil {
		send()
	}
	return exists
}

// updateRecordLocked changes the local record under persistMu and returns its pending write, nil for none.
func (s *Store) updateRecordLocked(id string, initial *row, change func(v *row) bool) (send func(), exists bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, revoked := s.revokedGuests[id]; revoked {
		return nil, false
	}
	v, ok := s.rows[id]
	if !ok {
		if initial == nil {
			return nil, false
		}
		v = *initial
	}
	if !change(&v) {
		return nil, true
	}
	return s.sendLocked(s.storeLocked(id, v)), true
}

// sendLocked is the write that tells the hub of v, for after mu is let go of; nil without a connection (mu held).
func (s *Store) sendLocked(v Saved) func() {
	persist := s.persist
	if persist == nil {
		return nil
	}
	return func() { persist(v.session, v) }
}

// storeLocked writes v, with what was pending for it and what the record already restricts, as session id's record (mu
// held), keeping guestRooms right. It returns the record it stored: persist that one, not v.
func (s *Store) storeLocked(id string, v row) Saved {
	old := s.rows[id]
	v.pane.keepRun(old.pane, old.launch.startedAt.Equal(v.launch.startedAt) && old.launch.incarnation == v.launch.incarnation)
	if old.access.guestRoomID != v.access.guestRoomID {
		s.guestRooms = nil
	}
	v.access.takePendingTaint(id, &s.pendingTaint)
	v.access.takePendingBoundary(id, &s.pendingBoundary)
	v.access.keepRestrictions(old.access)
	s.rows[id] = v
	return Saved{session: id, saved: v}
}

// storeAndUnlock ends an operation that holds persistMu and mu: it stores v, lets go of mu and sends the hub what it
// stored. It returns whether there was a way to send it.
func (s *Store) storeAndUnlock(id string, v row) bool {
	send := s.sendLocked(s.storeLocked(id, v))
	s.mu.Unlock()
	if send != nil {
		send()
	}
	return send != nil
}

// dropLocked removes session id's record (mu held), keeping guestRooms right. It returns the record with what was
// pending for it, to persist as a tombstone; the pending entry stays, for reads of the id now without a record.
func (s *Store) dropLocked(id string) row {
	old := s.rows[id]
	if old.access.guestRoomID != "" {
		s.guestRooms = nil
	}
	delete(s.rows, id)
	old.access.addPending(id, &s.pendingTaint, &s.pendingBoundary)
	return old
}

// preserveLocked applies put's rules for an existing record to v (mu held).
func (s *Store) preserveLocked(id string, v row) (row, bool) {
	if _, revoked := s.revokedGuests[id]; revoked {
		return v, false
	}
	v.access.takePendingTaint(id, &s.pendingTaint)
	if old, ok := s.rows[id]; ok {
		v.mergeExisting(old)
	} else {
		v.segment.tidyInputs()
	}
	return v, true
}

// put writes the record of a start, with what one that is there already keeps. It reports only whether its persistence
// callback was invoked, not whether the one-way notification reached durable storage.
func (s *Store) put(id string, v row) bool {
	s.persistMu.Lock()
	defer s.persistMu.Unlock()
	return s.putPersistLocked(id, v)
}

func (s *Store) putPersistLocked(id string, v row) bool {
	s.mu.Lock()
	v, ok := s.preserveLocked(id, v)
	if !ok {
		s.mu.Unlock()
		return false
	}
	s.indexStartAlias(id, v.launch.launchTranscript)
	return s.storeAndUnlock(id, v)
}

// keepLaunchMetadata takes over from prev, the record v replaces or is merged into, what v leaves open.
func (v *row) keepLaunchMetadata(prev row) {
	isolated := v.access.isolated() || prev.access.visitor
	v.compact.keepProfile(prev.compact)
	v.segment.raiseFence(prev.segment)
	v.launch.keep(prev.launch)
	v.access.keep(prev.access)
	v.send.keep(prev.send, isolated)
}

// mergeExisting is what a whole new record keeps of old, the one it replaces.
func (v *row) mergeExisting(old row) {
	v.access.keepCleared(old.access)
	v.keepLaunchMetadata(old)
	v.launch.keepExisting(old.launch)
	v.segment.keepExisting(old.segment)
	v.compact.keepExisting(old.compact)
	v.lineage.keepExisting(old.lineage)
	v.pane.keepExisting(old.pane)
	v.run.keepExisting(old.run)
	v.send.keepRuntimeAssistant(old.send, v.pane.pane != "")
	v.access.keepExisting(old.access)
}

// indexStartAlias is called with mu held.
func (s *Store) indexStartAlias(id, transcript string) {
	if transcript == "" || transcript == id {
		return
	}
	if s.startAliases == nil {
		s.startAliases = make(map[string]string)
	}
	s.startAliases[transcript] = id
}

// startedRow is the record of a started session that has none yet.
func startedRow(started *proto.Session) row {
	return row{launch: launchedAt(started.Launcher, started.Cwd, time.Now().UTC())}
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
