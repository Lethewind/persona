package meetingsessionapp

import (
	"context"

	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/meetingsession"
	"github.com/nwverse/persona/server/internal/meetingsession/meetingsessionadapt"
	"github.com/nwverse/persona/server/internal/meetingsessionwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// JustMeSent marks the Just me turn a message is about to start; the undo closure is discarded for the fire-and-forget
// send path.
func (s *Service) JustMeSent(machine, session string) {
	s.JustMeMark(machine, session)
}

// JustMeMark is the legacy fire-and-forget entry. New failure-aware callers should use JustMeMarkE so a read or write
// failure can refuse the send instead of proceeding without a reliable private-turn mark.
func (s *Service) JustMeMark(machine, session string) func() {
	rollback, _ := s.JustMeMarkE(machine, session)
	if rollback == nil {
		return func() {}
	}
	return rollback
}

// JustMeMarkE marks the provisional Just me turn and returns an undo that restores the previous mark (or removes this
// one) when the send did not deliver and the turn never started. A read failure returns no undo and the error. A save
// failure returns both the rollback and the error: the conservative in-memory mark stays installed for a caller that
// cannot refuse the send, while the bridge refuses to start a send whose mark was not persisted.
func (s *Service) JustMeMarkE(machine, session string) (func(), error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadJustMeLocked(context.Background()); err != nil {
		return nil, err
	}
	if s.justMeProvisional == nil {
		s.justMeProvisional = map[*meetingsessionwire.JustMeRecord]*justMeProvNode{}
	}
	key := s.machineKey(machine, session)
	var node *justMeProvNode
	if current := s.justMe[key]; current != nil {
		if prevNode, ok := s.justMeProvisional[current]; ok {
			node = &justMeProvNode{
				prev: current,
				base: prevNode.base,
			}
		} else {
			copy := *current
			node = &justMeProvNode{
				base: &copy,
			}
		}
	} else {
		node = &justMeProvNode{}
	}
	mark := &meetingsessionwire.JustMeRecord{
		MachineID: wireids.MachineID(machine),
		SessionID: wireids.SessionID(session),
		SentAt:    s.clock.Now(),
	}
	s.justMeProvisional[mark] = node
	s.justMe[key] = mark
	rollback := func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if err := s.loadJustMeLocked(context.Background()); err != nil {
			return
		}
		node.rolledBack = true
		curKey := s.machineKey(machine, session)
		if s.justMe[curKey] != mark || mark.Started {
			return
		}
		delete(s.justMeProvisional, mark)
		var restoredProv *meetingsessionwire.JustMeRecord
		for anc := node.prev; anc != nil; {
			ancNode, ok := s.justMeProvisional[anc]
			if !ok {
				break
			}
			if !ancNode.rolledBack && !anc.Started {
				restoredProv = anc
				break
			}
			delete(s.justMeProvisional, anc)
			anc = ancNode.prev
		}
		if restoredProv != nil {
			s.justMe[curKey] = restoredProv
		} else if node.base != nil {
			copy := *node.base
			s.justMe[curKey] = &copy
		} else {
			delete(s.justMe, curKey)
		}
		s.sweepJustMeLocked(s.Now())
		s.saveJustMeLocked()
	}
	return rollback, s.saveJustMeMarkE()
}

// saveJustMeMarkE persists the current Just me book and reports the failure to the caller as well as the service's
// diagnostic hook. The mutex is held.
func (s *Service) saveJustMeMarkE() error {
	if s.store == nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), saveTimeout)
	defer cancel()
	if err := s.store.PutSetting(ctx, JustMeKey, s.justMe); err != nil {
		s.reportSaveError(err)
		return err
	}
	return nil
}

// JustMeStarted records a Just me session seen working. newTurn marks a turn after a stop; woken marks one started by
// held background work's report. The pure branch table decides begin, reopen, drop or keep.
func (s *Service) JustMeStarted(machine, session string, newTurn, woken bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadJustMeLocked(context.Background()); err != nil {
		return
	}
	key := s.machineKey(machine, session)
	rec := s.justMe[key]
	if rec == nil {
		return
	}
	mark, fail := decodeJustMe(*rec)
	if fail != nil {
		return
	}
	kind := meetingsession.StartKindSame()
	if newTurn {
		kind = meetingsession.StartKindNew()
	}
	wake := meetingsession.WakeStateLive()
	if woken {
		wake = meetingsession.WakeStateFromReport()
	}
	switch decision := meetingsession.JustMeStartDecision(mark, kind, wake); {
	case decision.Begins():
		s.pruneJustMeProvisionalLocked(rec)
		row := meetingsessionadapt.JustMeToRecord(mark.MarkStarted())
		s.justMe[key] = &row
		s.saveJustMeLocked()
	case decision.Reopens():
		s.pruneJustMeProvisionalLocked(rec)
		row := meetingsessionadapt.JustMeToRecord(mark.ContinueSameWork())
		s.justMe[key] = &row
		s.saveJustMeLocked()
	case decision.Drops():
		s.pruneJustMeProvisionalLocked(rec)
		delete(s.justMe, key)
		s.saveJustMeLocked()
	case decision.Keeps():
		return
	}
}

// JustMeEnded records a Just me turn stopped; held says background work is still running. Repeated ends are idempotent.
func (s *Service) JustMeEnded(machine, session string, held bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadJustMeLocked(context.Background()); err != nil {
		return
	}
	key := s.machineKey(machine, session)
	rec := s.justMe[key]
	if rec == nil {
		return
	}
	mark, fail := decodeJustMe(*rec)
	if fail != nil || !mark.HasStarted() || mark.HasEnded() {
		return
	}
	hold := meetingsession.HoldReleased()
	if held {
		hold = meetingsession.HoldHeld()
	}
	s.pruneJustMeProvisionalLocked(rec)
	row := meetingsessionadapt.JustMeToRecord(mark.EndAt(s.Now(), hold))
	s.justMe[key] = &row
	s.saveJustMeLocked()
}

// JustMeNow is the Reader answer: the turn running or just ended is a Just me turn, or its message is on its way. An
// empty session is false; a book that cannot be read is conservatively true because the turn may be private.
func (s *Service) JustMeNow(machine, session string) bool {
	if session == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.loadJustMeLocked(context.Background()); err != nil {
		return true
	}
	rec := s.justMe[s.machineKey(machine, session)]
	if rec == nil {
		return false
	}
	mark, fail := decodeJustMe(*rec)
	if fail != nil {
		return true
	}
	return mark.WithinMax(instant.At(s.clock.Now()))
}
