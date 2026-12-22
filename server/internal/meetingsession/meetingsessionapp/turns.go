package meetingsessionapp

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/meetingsession"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionadapt"
	"github.com/nwverse/persona/server/internal/meetingsessionwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// TurnSent marks the turn a batch is about to start in machine's session, before the send returns. It returns the mark
// time. A book that cannot be read fails the send: the turn could not be told from the user's.
func (s *Service) TurnSent(ctx context.Context, machine, session, domain string, persona bool) (time.Time, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadTurnsLocked(ctx); err != nil {
		return time.Time{}, err
	}
	now := s.clock.Now()
	rec := &meetingsessionwire.TurnRecord{
		MachineID: wireids.MachineID(machine),
		SessionID: wireids.SessionID(session),
		DomainID:  meetingsessionwire.DomainID(domain),
		SentAt:    now,
		Persona:   persona,
	}
	key := s.machineKey(machine, session)
	s.turns[key] = rec
	s.saveTurnsLocked()
	return now, nil
}

// TurnUnsent takes back the mark sent at at when the send was refused and the turn never started. It does not load the
// book itself: the send path already marked it, and a nil book has nothing to undo.
func (s *Service) TurnUnsent(machine, session string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.turns == nil {
		return
	}
	s.rekeyTurnsLocked()
	key := s.machineKey(machine, session)
	rec := s.turns[key]
	if rec == nil || rec.Started || !rec.SentAt.Equal(at) {
		return
	}
	delete(s.turns, key)
	s.saveTurnsLocked()
}

// TurnStarted records that machine's session is seen working. newTurn says it was seen stopped before. A meeting room
// is always a meeting turn. A book that cannot be read answers false, as the previous book did.
func (s *Service) TurnStarted(machine, session string, newTurn bool) bool {
	if s.IsRoom(session) {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadTurnsLocked(context.Background()); err != nil {
		return false
	}
	key := s.machineKey(machine, session)
	rec := s.turns[key]
	if rec == nil {
		return false
	}
	turn, fail := decodeTurn(*rec)
	if fail != nil {
		return false
	}
	kind := meetingsession.StartKindSame()
	if newTurn {
		kind = meetingsession.StartKindNew()
	}
	switch decision := meetingsession.TurnStartDecision(turn, kind); {
	case decision.Begins():
		row := meetingsessionadapt.TurnToRecord(turn.MarkStarted())
		s.turns[key] = &row
		s.saveTurnsLocked()
		return true
	case decision.Continues():
		return true
	case decision.Superseded():
		delete(s.turns, key)
		s.saveTurnsLocked()
		return false
	}
	return false
}

// TurnEnded records that machine's session stopped. A meeting room is always a meeting turn. Repeated ends are
// idempotent. A book that cannot be read answers false.
func (s *Service) TurnEnded(machine, session string) bool {
	if s.IsRoom(session) {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadTurnsLocked(context.Background()); err != nil {
		return false
	}
	key := s.machineKey(machine, session)
	rec := s.turns[key]
	if rec == nil {
		return false
	}
	turn, fail := decodeTurn(*rec)
	if fail != nil || !turn.HasStarted() {
		return false
	}
	if turn.HasEnded() {
		return true
	}
	row := meetingsessionadapt.TurnToRecord(turn.EndAt(s.Now()))
	s.turns[key] = &row
	s.saveTurnsLocked()
	return true
}

// TurnStopped applies the restart/stop-list fallback: a stop row that is a terminal status ends a seen, open mark when
// the row is from after the send or the observation follows a restart. It reports whether it ended a meeting turn.
func (s *Service) TurnStopped(machine, session string, status meetingsession.StopStatus, updatedAt time.Time, restarted bool) bool {
	if !status.Accepted() {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadTurnsLocked(context.Background()); err != nil {
		return false
	}
	key := s.machineKey(machine, session)
	rec := s.turns[key]
	if rec == nil {
		return false
	}
	turn, fail := decodeTurn(*rec)
	if fail != nil {
		return false
	}
	restart := meetingsession.RestartStateLive()
	if restarted {
		restart = meetingsession.RestartStateRestarted()
	}
	if !turn.StopEnds(status, instant.At(updatedAt), restart) {
		return false
	}
	row := meetingsessionadapt.TurnToRecord(turn.EndAt(s.Now()))
	s.turns[key] = &row
	s.saveTurnsLocked()
	return true
}

// TurnUserSpoke drops an open mark when the user sends the session a message of their own. An ended mark stays for the
// post-turn hooks. A read failure leaves the mark in place.
func (s *Service) TurnUserSpoke(machine, session string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadTurnsLocked(context.Background()); err != nil {
		return
	}
	key := s.machineKey(machine, session)
	rec := s.turns[key]
	if rec == nil {
		return
	}
	turn, fail := decodeTurn(*rec)
	if fail != nil || turn.HasEnded() {
		return
	}
	delete(s.turns, key)
	s.saveTurnsLocked()
}

// TurnPrompt applies an Agent UserPromptSubmit event the node says is the user's own. hasSpooledAt reports whether a
// valid spooled time was parsed; an absent time clears the mark, while an unparsable time must not reach this call (the
// caller keeps the mark). A Persona conversation and an ended mark are left untouched.
func (s *Service) TurnPrompt(machine, session string, spooledAt time.Time, hasSpooledAt bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadTurnsLocked(context.Background()); err != nil {
		return
	}
	key := s.machineKey(machine, session)
	rec := s.turns[key]
	if rec == nil {
		return
	}
	turn, fail := decodeTurn(*rec)
	if fail != nil {
		return
	}
	spooled := opt.None[instant.Instant]()
	if hasSpooledAt {
		spooled = opt.Some(instant.At(spooledAt))
	}
	if !turn.PromptClears(spooled) {
		return
	}
	delete(s.turns, key)
	s.saveTurnsLocked()
}

// TurnNow is the Reader answer for pushes, triage and task views: a started meeting turn, or a meeting room. A read
// failure answers false, matching the previous book.
func (s *Service) TurnNow(machine, session string) bool {
	if s.IsRoom(session) {
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadTurnsLocked(context.Background()); err != nil {
		return false
	}
	rec := s.turns[s.machineKey(machine, session)]
	if rec == nil {
		return false
	}
	turn, fail := decodeTurn(*rec)
	if fail != nil {
		return false
	}
	return turn.HasStarted()
}

// TurnRunning reports whether a meeting turn may be running now (sent and not ended). Unlike TurnNow it returns the
// read error so the tool-refusal caller can refuse conservatively instead of allowing.
func (s *Service) TurnRunning(ctx context.Context, machine, session string) (bool, error) {
	if session == "" {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadTurnsLocked(ctx); err != nil {
		return false, err
	}
	rec := s.turns[s.machineKey(machine, session)]
	if rec == nil {
		return false, nil
	}
	turn, fail := decodeTurn(*rec)
	if fail != nil {
		return false, nil
	}
	return turn.IsOpen(), nil
}

// TurnAgentRunning reports whether any open non-Persona meeting turn runs on machine, for an Agent MCP call that names
// no session of its own. It returns the read error for conservative refusal.
func (s *Service) TurnAgentRunning(ctx context.Context, machine string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadTurnsLocked(ctx); err != nil {
		return false, err
	}
	prefix := s.canonicalMachine(machine) + "/"
	for key, rec := range s.turns {
		if strings.HasPrefix(key, prefix) && !rec.Persona && rec.EndedAt.IsZero() {
			return true, nil
		}
	}
	return false, nil
}
