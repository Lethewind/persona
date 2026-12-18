package meetingsessionapp

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/meetingsessionwire"
)

// guestKeep is how long a non-room guest conversation is remembered after it started. Meeting rooms are kept until
// deleted and are exempt from the age sweep.
const guestKeep = 30 * 24 * time.Hour

// IsRoom reports whether session is a meeting room on any machine. The guest map is keyed by session id alone, so the
// machine is not part of this question. A read failure answers false: what cannot be told is no room.
func (s *Service) IsRoom(session string) bool {
	if session == "" {
		return false
	}
	// The host supplies the live room book until guests move into this domain (PR-B3-3). It is read without this
	// service's mutex: the turn callers invoke IsRoom before taking that lock, and the host book has its own lock.
	if s.roomCheck != nil {
		return s.roomCheck(session)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadGuestsLocked(context.Background()); err != nil {
		return false
	}
	guest := s.guests[session]
	return guest != nil && guest.Kind == meetingsessionwire.GuestKindMeeting
}

// RoomOf returns the domain reference (the historical recording id) of session's meeting room on machine. It reports
// found=false for a missing or non-meeting guest, a different machine under the host same-machine rule, or an empty
// session. A read failure returns the error so callers can refuse.
func (s *Service) RoomOf(ctx context.Context, machine, session string) (string, bool, error) {
	if session == "" {
		return "", false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadGuestsLocked(ctx); err != nil {
		return "", false, err
	}
	guest := s.guests[session]
	if guest == nil || guest.Kind != meetingsessionwire.GuestKindMeeting {
		return "", false, nil
	}
	if !s.sameMachine(string(guest.MachineID), machine) {
		return "", false, nil
	}
	return string(guest.DomainID), true, nil
}

// GuestOf reports whether session is a guest on machine and returns its tools. Unlike RoomOf, the machine match is an
// exact id comparison, matching the previous guestOf. A read failure returns the error.
func (s *Service) GuestOf(ctx context.Context, machine, session string) ([]string, bool, error) {
	if session == "" {
		return nil, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadGuestsLocked(ctx); err != nil {
		return nil, false, err
	}
	guest := s.guests[session]
	if guest == nil || string(guest.MachineID) != machine {
		return nil, false, nil
	}
	return slices.Clone(guest.Tools), true, nil
}

// PutGuest stores a guest conversation and applies the 30-day retention sweep to non-room guests before inserting. The
// stored time is stamped with the injected clock, as the previous guestPut did. It returns the save error.
func (s *Service) PutGuest(ctx context.Context, session string, guest meetingsessionwire.GuestRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadGuestsLocked(ctx); err != nil {
		return err
	}
	now := s.clock.Now().UTC()
	for key, existing := range s.guests {
		if existing.Kind != meetingsessionwire.GuestKindMeeting && now.Sub(existing.At) > guestKeep {
			delete(s.guests, key)
		}
	}
	guest.At = now
	row := guest
	s.guests[session] = &row
	return s.saveGuestsLocked(ctx)
}
